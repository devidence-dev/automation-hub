package emailsync

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/mail"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"go.uber.org/zap"

	"automation-hub/internal/messages"
)

// telegramMaxMessageRunes is Telegram's Bot API text message limit.
const telegramMaxMessageRunes = 4096

// UserLister reads users from lldap.
type UserLister interface {
	ListUsers(ctx context.Context) ([]User, error)
}

// DestinationClient lists and creates Cloudflare Email Routing destinations.
type DestinationClient interface {
	ListDestinations(ctx context.Context) ([]Destination, error)
	CreateDestination(ctx context.Context, email string) error
}

// Notifier sends HTML notifications to Telegram.
type Notifier interface {
	SendHTML(chatID, message string) error
}

// SyncerConfig controls filtering, limit warnings, and notification routing for Syncer.
type SyncerConfig struct {
	ExcludeUsers   []string
	WarnThreshold  int
	Limit          int
	TelegramChatID string
}

// Result summarizes one sync run.
type Result struct {
	Created       []string
	ExistingCount int
	TotalAfter    int
	LimitWarning  bool
}

// Syncer reconciles lldap user emails into Cloudflare Email Routing destination addresses.
// It only creates missing destinations and never deletes or recreates existing ones.
type Syncer struct {
	lldap         UserLister
	cloudflare    DestinationClient
	notifier      Notifier
	catalog       *messages.Catalog
	logger        *zap.Logger
	chatID        string
	excluded      map[string]struct{}
	warnThreshold int
	limit         int
	mu            sync.Mutex
	lastFailure   string
}

// NewSyncer builds a Syncer from its dependencies and configuration.
func NewSyncer(lldap UserLister, cloudflare DestinationClient, notifier Notifier, catalog *messages.Catalog, cfg SyncerConfig, logger *zap.Logger) *Syncer {
	if logger == nil {
		logger = zap.NewNop()
	}
	excluded := make(map[string]struct{}, len(cfg.ExcludeUsers))
	for _, u := range cfg.ExcludeUsers {
		if key := strings.ToLower(strings.TrimSpace(u)); key != "" {
			excluded[key] = struct{}{}
		}
	}
	return &Syncer{
		lldap:         lldap,
		cloudflare:    cloudflare,
		notifier:      notifier,
		catalog:       catalog,
		logger:        logger,
		chatID:        cfg.TelegramChatID,
		excluded:      excluded,
		warnThreshold: cfg.WarnThreshold,
		limit:         cfg.Limit,
	}
}

// RunScheduled executes one sync run for the cron scheduler. Outcomes are logged and notified.
func (s *Syncer) RunScheduled() {
	_, _ = s.Run(context.Background())
}

// Run fetches lldap users and Cloudflare destinations, creates any missing valid addresses,
// and notifies Telegram only when destinations are created or an error occurs.
func (s *Syncer) Run(ctx context.Context) (Result, error) {
	users, err := s.lldap.ListUsers(ctx)
	if err != nil {
		s.logger.Error("Email routing sync failed to list lldap users", zap.Error(err))
		s.notifyFailure("lldap")
		return Result{}, err
	}

	destinations, err := s.cloudflare.ListDestinations(ctx)
	if err != nil {
		s.logger.Error("Email routing sync failed to list Cloudflare destinations", zap.Error(err))
		s.notifyFailure("cloudflare list")
		return Result{}, err
	}

	missing := s.findMissing(users, destinations)
	if len(missing) == 0 {
		s.resetLastFailure()
		s.logger.Info("Email routing sync complete with no changes",
			zap.Int("users", len(users)),
			zap.Int("destinations", len(destinations)))
		return Result{ExistingCount: len(destinations), TotalAfter: len(destinations)}, nil
	}

	return s.createMissing(ctx, missing, len(destinations))
}

func (s *Syncer) findMissing(users []User, destinations []Destination) []string {
	existing := make(map[string]struct{}, len(destinations))
	for _, d := range destinations {
		if key := strings.ToLower(strings.TrimSpace(d.Email)); key != "" {
			existing[key] = struct{}{}
		}
	}

	queued := make(map[string]struct{})
	var missing []string
	for _, u := range users {
		email, ok := s.candidateEmail(u)
		if !ok {
			continue
		}
		key := strings.ToLower(email)
		if _, exists := existing[key]; exists {
			continue
		}
		if _, dup := queued[key]; dup {
			continue
		}
		queued[key] = struct{}{}
		missing = append(missing, email)
	}
	slices.Sort(missing)
	return missing
}

func (s *Syncer) candidateEmail(u User) (string, bool) {
	userKey := strings.ToLower(strings.TrimSpace(u.ID))
	if _, skip := s.excluded[userKey]; skip {
		return "", false
	}
	email := strings.TrimSpace(u.Email)
	if email == "" {
		return "", false
	}
	if !IsValidEmail(email) {
		s.logger.Warn("Skipping lldap user with invalid email address", zap.String("user_id", u.ID))
		return "", false
	}
	return email, true
}

func (s *Syncer) createMissing(ctx context.Context, missing []string, existingCount int) (Result, error) {
	var created []string
	var failed []string
	var errs []error

	for _, email := range missing {
		if err := s.cloudflare.CreateDestination(ctx, email); err != nil {
			s.logger.Error("Failed to create Cloudflare destination address", zap.String("email", email), zap.Error(err))
			failed = append(failed, email)
			errs = append(errs, err)
			continue
		}
		created = append(created, email)
	}

	totalAfter := existingCount + len(created)
	limitWarn := s.warnThreshold > 0 && totalAfter >= s.warnThreshold
	if limitWarn {
		s.logger.Warn("Approaching Cloudflare Email Routing destination address limit",
			zap.Int("total", totalAfter),
			zap.Int("limit", s.limit))
	}

	res := Result{
		Created:       created,
		ExistingCount: existingCount,
		TotalAfter:    totalAfter,
		LimitWarning:  limitWarn,
	}

	if len(created) > 0 {
		s.notifyCreated(created, totalAfter, limitWarn)
		s.logger.Info("Email routing sync created Cloudflare destinations",
			zap.Int("created", len(created)),
			zap.Int("total", totalAfter))
	}
	if len(errs) > 0 {
		s.notifyCreateFailure(failed)
		return res, errors.Join(errs...)
	}
	s.resetLastFailure()
	return res, nil
}

func (s *Syncer) notifyCreated(created []string, totalAfter int, limitWarn bool) {
	msg, err := s.formatCreatedMessage(created, totalAfter, limitWarn)
	if err != nil {
		s.logger.Error("Failed to render email routing sync message", zap.Error(err))
		return
	}
	s.sendHTML(msg)
}

func (s *Syncer) notifyFailure(stage string) {
	if s.catalog == nil {
		return
	}
	msg, err := s.renderFailure(stage)
	if err != nil {
		s.logger.Error("Failed to render email routing sync failure message", zap.Error(err))
		return
	}
	s.deliverFailure(msg)
}

func (s *Syncer) notifyCreateFailure(failed []string) {
	if s.catalog == nil {
		return
	}
	msg, err := s.formatCreateFailureMessage(failed)
	if err != nil {
		s.logger.Error("Failed to render email routing sync failure message", zap.Error(err))
		return
	}
	s.deliverFailure(msg)
}

func (s *Syncer) renderFailure(stage string) (string, error) {
	return s.catalog.Render("email_routing_sync.failed", map[string]string{
		"stage": html.EscapeString(stage),
	})
}

func (s *Syncer) formatCreateFailureMessage(failed []string) (string, error) {
	const prefix = "cloudflare create"
	if len(failed) == 0 {
		return s.renderFailure(prefix)
	}
	full, err := s.renderFailure(prefix + ": " + strings.Join(failed, ", "))
	if err != nil {
		return "", err
	}
	if utf8.RuneCountInString(full) <= telegramMaxMessageRunes {
		return full, nil
	}
	return s.fitFailureMessage(prefix, failed)
}

func (s *Syncer) fitFailureMessage(prefix string, failed []string) (string, error) {
	for keep := len(failed) - 1; keep >= 0; keep-- {
		stage := formatTruncatedFailureStage(prefix, failed[:keep], len(failed)-keep)
		candidate, err := s.renderFailure(stage)
		if err != nil {
			return "", err
		}
		if utf8.RuneCountInString(candidate) <= telegramMaxMessageRunes {
			return candidate, nil
		}
	}
	return s.renderFailure(prefix)
}

func formatTruncatedFailureStage(prefix string, kept []string, dropped int) string {
	if len(kept) == 0 {
		return fmt.Sprintf("%s: … and %d more", prefix, dropped)
	}
	return fmt.Sprintf("%s: %s, … and %d more", prefix, strings.Join(kept, ", "), dropped)
}

func (s *Syncer) resetLastFailure() {
	s.mu.Lock()
	s.lastFailure = ""
	s.mu.Unlock()
}

func (s *Syncer) deliverFailure(msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lastFailure == msg {
		return
	}
	if s.sendHTML(msg) {
		s.lastFailure = msg
	}
}

func (s *Syncer) sendHTML(msg string) bool {
	if s.notifier == nil || s.chatID == "" {
		return false
	}
	if err := s.notifier.SendHTML(s.chatID, msg); err != nil {
		s.logger.Error("Failed to send email routing sync Telegram notification", zap.Error(err))
		return false
	}
	return true
}

func (s *Syncer) formatCreatedMessage(created []string, totalAfter int, limitWarn bool) (string, error) {
	if s.catalog == nil {
		return "", errors.New("message catalog is nil")
	}
	header, err := s.catalog.Render("email_routing_sync.created_header", map[string]string{
		"count": strconv.Itoa(len(created)),
	})
	if err != nil {
		return "", err
	}
	footer, err := s.catalog.Render("email_routing_sync.created_footer", nil)
	if err != nil {
		return "", err
	}

	tail := []string{footer}
	if limitWarn {
		warn, err := s.catalog.Render("email_routing_sync.limit_warning", map[string]string{
			"total": strconv.Itoa(totalAfter),
			"limit": strconv.Itoa(s.limit),
		})
		if err != nil {
			return "", err
		}
		tail = append(tail, warn)
	}

	items := make([]string, 0, len(created))
	for _, email := range created {
		line, err := s.catalog.Render("email_routing_sync.created_item", map[string]string{
			"email": html.EscapeString(email),
		})
		if err != nil {
			return "", err
		}
		items = append(items, line)
	}

	return s.fitCreatedMessage(header, items, tail)
}

func (s *Syncer) fitCreatedMessage(header string, items, tail []string) (string, error) {
	full := joinMessage(header, items, "", tail)
	if utf8.RuneCountInString(full) <= telegramMaxMessageRunes {
		return full, nil
	}
	for keep := len(items) - 1; keep >= 0; keep-- {
		more, err := s.catalog.Render("email_routing_sync.more_items", map[string]string{
			"count": strconv.Itoa(len(items) - keep),
		})
		if err != nil {
			return "", err
		}
		candidate := joinMessage(header, items[:keep], more, tail)
		if utf8.RuneCountInString(candidate) <= telegramMaxMessageRunes {
			return candidate, nil
		}
	}
	return joinMessage(header, nil, "", tail), nil
}

func joinMessage(header string, items []string, more string, tail []string) string {
	lines := make([]string, 0, 1+len(items)+1+len(tail))
	lines = append(lines, header)
	lines = append(lines, items...)
	if more != "" {
		lines = append(lines, more)
	}
	lines = append(lines, "")
	lines = append(lines, tail...)
	return strings.Join(lines, "\n")
}

// IsValidEmail reports whether raw is a bare, well-formed email address suitable for Cloudflare Email Routing.
func IsValidEmail(raw string) bool {
	if raw == "" || len(raw) > 254 || strings.ContainsAny(raw, " \t\r\n") {
		return false
	}
	addr, err := mail.ParseAddress(raw)
	if err != nil || addr.Address != raw {
		return false
	}
	local, domain, ok := strings.Cut(raw, "@")
	if !ok || local == "" || len(local) > 64 || strings.Contains(domain, "@") {
		return false
	}
	return isValidDomain(domain)
}

func isValidDomain(domain string) bool {
	if domain == "" || !strings.Contains(domain, ".") {
		return false
	}
	labels := strings.Split(domain, ".")
	for _, label := range labels {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
	}
	return len(labels[len(labels)-1]) >= 2
}

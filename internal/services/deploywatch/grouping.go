package deploywatch

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"go.uber.org/zap"
)

// maxMessageUnits is Telegram's protocol limit for message text length, counted in UTF-16 code units.
const maxMessageUnits = 4096

// rolloutRenderer renders catalog Messages and fragments and publishes standalone messages.
// *CatalogNotifier implements this interface.
type rolloutRenderer interface {
	Render(msg Message) (string, error)
	Publish(msg Message) (int, error)
	Fragment(key string, vars map[string]string) (string, error)
}

// GroupingConfig holds the settings for NewGroupingNotifier.
type GroupingConfig struct {
	ChatID string
	Window time.Duration
	// MaxHold is how long an in-progress line may keep the window open past the last event.
	// Wire it to rollout_timeout plus poll_interval: a live rollout ends with a terminal event
	// within that bound, since timed out is emitted on the poll after rollout_timeout.
	MaxHold time.Duration
	Now     func() time.Time
	Logger  *zap.Logger
}

type entryState int

const (
	stateInProgress entryState = iota
	stateCompleted
	stateFailed
	stateTimedOut
)

type summaryEntry struct {
	key    string
	latest Message
	state  entryState
}

type groupingNotifier struct {
	renderer rolloutRenderer
	sender   HTMLPublisher
	chatID   string
	window   time.Duration
	maxHold  time.Duration
	now      func() time.Time
	logger   *zap.Logger

	mu        sync.Mutex
	lastEvent time.Time
	anchorID  int
	entries   []*summaryEntry
	index     map[string]*summaryEntry
}

// NewGroupingNotifier decorates renderer so rollout events arriving within cfg.Window share one
// Telegram message edited in place. Failed and timed-out events always send a separate message
// in addition to updating the open summary.
func NewGroupingNotifier(renderer rolloutRenderer, sender HTMLPublisher, cfg GroupingConfig) Notifier {
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	logger := cfg.Logger
	if logger == nil {
		logger = zap.NewNop()
	}
	return &groupingNotifier{
		renderer: renderer,
		sender:   sender,
		chatID:   cfg.ChatID,
		window:   cfg.Window,
		maxHold:  cfg.MaxHold,
		now:      now,
		logger:   logger,
		index:    make(map[string]*summaryEntry),
	}
}

// Notify delivers msg, grouping Deployment rollout events into the open window and forwarding
// any other key directly to renderer.Publish.
func (g *groupingNotifier) Notify(msg Message) error {
	state, ok := stateFromKey(msg.Key)
	if !ok {
		_, err := g.renderer.Publish(msg)
		return err
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	now := g.now()
	g.expireIfIdle(now)
	g.lastEvent = now
	entry := g.upsert(msg, state)

	var alertErr error
	if isFailureState(state) {
		_, alertErr = g.renderer.Publish(msg)
	}

	summaryErr := g.publishSummary(msg, entry)
	return errors.Join(alertErr, summaryErr)
}

// expireIfIdle clears the window when at least g.window has elapsed since lastEvent and either no
// Deployment in the window is still in progress or the in-progress line has held it for g.maxHold.
func (g *groupingNotifier) expireIfIdle(now time.Time) {
	idle := now.Sub(g.lastEvent)
	if len(g.entries) == 0 || idle < g.window || g.holdsWindow(idle) {
		return
	}
	g.resetWindow()
}

// holdsWindow reports whether an in-progress line still keeps the window open after idle time.
// A line idle past maxHold lost its terminal event, so it no longer holds the window.
func (g *groupingNotifier) holdsWindow(idle time.Duration) bool {
	return idle < g.maxHold && g.hasInProgress()
}

func (g *groupingNotifier) hasInProgress() bool {
	for _, e := range g.entries {
		if e.state == stateInProgress {
			return true
		}
	}
	return false
}

func (g *groupingNotifier) resetWindow() {
	g.anchorID = 0
	g.entries = nil
	clear(g.index)
}

func (g *groupingNotifier) resetToEntry(entry *summaryEntry) {
	g.resetWindow()
	g.entries = []*summaryEntry{entry}
	g.index[entry.key] = entry
}

// upsert inserts or updates the entry for msg while keeping first-appearance order.
func (g *groupingNotifier) upsert(msg Message, state entryState) *summaryEntry {
	key := msg.Vars["namespace"] + "/" + msg.Vars["deployment"]
	if existing, ok := g.index[key]; ok {
		existing.latest = msg
		existing.state = state
		return existing
	}
	entry := &summaryEntry{key: key, latest: msg, state: state}
	g.entries = append(g.entries, entry)
	g.index[key] = entry
	return entry
}

// publishSummary renders and delivers the summary message, splitting into a new window if the
// rendered text would exceed Telegram's 4096 UTF-16 code unit limit.
func (g *groupingNotifier) publishSummary(msg Message, entry *summaryEntry) error {
	if g.anchorID == 0 && isFailureState(entry.state) {
		return nil
	}
	text, err := g.renderText()
	if err != nil {
		return err
	}
	if utf16Units(text) > maxMessageUnits {
		g.resetToEntry(entry)
		if isFailureState(entry.state) {
			return nil
		}
		text, err = g.renderText()
		if err != nil {
			return err
		}
	}
	return g.editOrSend(msg, text)
}

// editOrSend edits the open summary anchor, falling back to SendHTMLMessage if the edit fails
// or when no anchor exists yet.
func (g *groupingNotifier) editOrSend(msg Message, text string) error {
	if g.anchorID != 0 {
		err := g.sender.EditHTML(g.chatID, g.anchorID, text)
		if err == nil {
			return nil
		}
		g.logger.Warn("Failed to edit rollout summary; sending new message",
			messageLogFields(msg,
				zap.String("chat_id", g.chatID),
				zap.Int("message_id", g.anchorID),
				zap.Error(err))...)
	}
	id, err := g.sender.SendHTMLMessage(g.chatID, text)
	if err != nil {
		g.logger.Error("Failed to send rollout summary",
			messageLogFields(msg,
				zap.String("chat_id", g.chatID),
				zap.Error(err))...)
		return fmt.Errorf("send summary %s: %w", msg.Key, err)
	}
	g.anchorID = id
	return nil
}

// renderText renders a single non-failed entry in detailed format, or the grouped summary header
// followed by one compact line per Deployment in first-appearance order.
func (g *groupingNotifier) renderText() (string, error) {
	if len(g.entries) == 1 && !isFailureState(g.entries[0].state) {
		return g.renderer.Render(g.entries[0].latest)
	}
	header, err := g.renderHeader()
	if err != nil {
		return "", err
	}
	parts := make([]string, 0, len(g.entries)+1)
	parts = append(parts, header)
	for _, entry := range g.entries {
		line, err := g.renderLine(entry)
		if err != nil {
			return "", err
		}
		parts = append(parts, line)
	}
	return strings.Join(parts, "\n"), nil
}

func (g *groupingNotifier) renderHeader() (string, error) {
	completed, inProgress, failed, timedOut := g.countStates()
	vars := map[string]string{
		"total": strconv.Itoa(len(g.entries)),
	}
	setPositiveCount(vars, "completed", completed)
	setPositiveCount(vars, "in_progress", inProgress)
	setPositiveCount(vars, "failed", failed)
	setPositiveCount(vars, "timed_out", timedOut)

	return g.renderer.Render(Message{
		Key:  KeyWatchSummaryHeader,
		Vars: vars,
		Lines: []OptionalLine{
			{Placeholder: "completed_part", Key: KeyWatchSummaryCompletedPart, Var: "completed"},
			{Placeholder: "in_progress_part", Key: KeyWatchSummaryInProgressPart, Var: "in_progress"},
			{Placeholder: "failed_part", Key: KeyWatchSummaryFailedPart, Var: "failed"},
			{Placeholder: "timed_out_part", Key: KeyWatchSummaryTimedOutPart, Var: "timed_out"},
		},
	})
}

func (g *groupingNotifier) countStates() (completed, inProgress, failed, timedOut int) {
	for _, e := range g.entries {
		switch e.state {
		case stateCompleted:
			completed++
		case stateInProgress:
			inProgress++
		case stateFailed:
			failed++
		case stateTimedOut:
			timedOut++
		}
	}
	return completed, inProgress, failed, timedOut
}

func (g *groupingNotifier) renderLine(entry *summaryEntry) (string, error) {
	changes, err := g.summaryChanges(entry.latest)
	if err != nil {
		return "", err
	}
	vars := map[string]string{
		"target":  entry.key,
		"changes": changes,
	}
	if entry.state == stateCompleted || entry.state == stateFailed {
		if dur := entry.latest.Vars["duration"]; dur != "" {
			vars["duration"] = dur
		}
	}
	return g.renderer.Render(Message{
		Key:  summaryLineKey(entry.state),
		Vars: vars,
		Lines: []OptionalLine{
			{Placeholder: "changes_part", Key: KeyWatchSummaryChangesPart, Var: "changes"},
			{Placeholder: "duration_part", Key: KeyWatchSummaryDurationPart, Var: "duration"},
		},
	})
}

// summaryChanges composes the compact changes string from raw values through renderer.Fragment
// so the outer CatalogNotifier.Render escapes the result once.
func (g *groupingNotifier) summaryChanges(msg Message) (string, error) {
	scalePart, err := g.summaryScalePart(msg.Causes)
	if err != nil {
		return "", err
	}
	imagePart, err := g.summaryImagePart(msg.Images)
	if err != nil {
		return "", err
	}
	iconPart, err := g.summaryIconPart(msg.Causes)
	if err != nil {
		return "", err
	}
	detailPart, err := g.joinNonEmpty(KeyWatchSummaryIconSeparator, iconPart, imagePart)
	if err != nil {
		return "", err
	}
	return g.joinNonEmpty(KeyWatchSummarySegmentSeparator, scalePart, detailPart)
}

func (g *groupingNotifier) summaryScalePart(causes []Item) (string, error) {
	for _, c := range causes {
		if c.Key == KeyWatchCauseScaled {
			return g.renderer.Fragment(KeyWatchSummaryCauseScaled, c.Vars)
		}
	}
	return "", nil
}

func (g *groupingNotifier) summaryImagePart(items []Item) (string, error) {
	if len(items) == 0 {
		return "", nil
	}
	parts := make([]string, 0, len(items))
	for _, item := range items {
		rendered, err := g.renderer.Fragment(item.Key, dropEmptyVars(item.Vars))
		if err != nil {
			return "", err
		}
		if rendered != "" {
			parts = append(parts, rendered)
		}
	}
	return g.joinFragments(parts, KeyWatchImageSeparator)
}

func (g *groupingNotifier) summaryIconPart(causes []Item) (string, error) {
	icons := make([]string, 0, len(causes))
	for _, c := range causes {
		key, ok := summaryCauseIconKey(c.Key)
		if !ok {
			continue
		}
		icon, err := g.renderer.Fragment(key, nil)
		if err != nil {
			return "", err
		}
		if icon != "" {
			icons = append(icons, icon)
		}
	}
	return g.joinFragments(icons, KeyWatchSummaryIconSeparator)
}

func (g *groupingNotifier) joinNonEmpty(sepKey string, values ...string) (string, error) {
	parts := make([]string, 0, len(values))
	for _, v := range values {
		if v != "" {
			parts = append(parts, v)
		}
	}
	return g.joinFragments(parts, sepKey)
}

func (g *groupingNotifier) joinFragments(parts []string, sepKey string) (string, error) {
	if len(parts) == 0 {
		return "", nil
	}
	if len(parts) == 1 {
		return parts[0], nil
	}
	sep, err := g.renderer.Fragment(sepKey, nil)
	if err != nil {
		return "", err
	}
	return strings.Join(parts, sep), nil
}

func setPositiveCount(vars map[string]string, key string, count int) {
	if count > 0 {
		vars[key] = strconv.Itoa(count)
	}
}

func stateFromKey(key string) (entryState, bool) {
	switch key {
	case KeyWatchStarted:
		return stateInProgress, true
	case KeyWatchCompleted:
		return stateCompleted, true
	case KeyWatchFailed:
		return stateFailed, true
	case KeyWatchTimedOut:
		return stateTimedOut, true
	default:
		return 0, false
	}
}

func summaryLineKey(state entryState) string {
	switch state {
	case stateInProgress:
		return KeyWatchSummaryStarted
	case stateCompleted:
		return KeyWatchSummaryCompleted
	case stateFailed:
		return KeyWatchSummaryFailed
	default:
		return KeyWatchSummaryTimedOut
	}
}

func summaryCauseIconKey(causeKey string) (string, bool) {
	switch causeKey {
	case KeyWatchCauseRestart:
		return KeyWatchSummaryCauseRestart, true
	case KeyWatchCauseTemplate:
		return KeyWatchSummaryCauseTemplate, true
	default:
		return "", false
	}
}

func isFailureState(state entryState) bool {
	return state == stateFailed || state == stateTimedOut
}

func utf16Units(s string) int {
	return len(utf16.Encode([]rune(s)))
}

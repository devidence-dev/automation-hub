package depreport

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"
)

// unknownValue stands in for a dep name or version that Renovate does not give.
const unknownValue = "?"

// Renovate datasource IDs for images and Helm charts.
const (
	dockerDatasource = "docker"
	helmDatasource   = "helm"
)

// regexManager is Renovate's key for custom regex managers. Only the dependency report Job declares
// them, for infrastructure versions such as k3s.
const regexManager = "regex"

// errorLevel is the Renovate log level from which a problem is listed as a scan error.
const errorLevel = 50

// Row is one listed update: one dep and one update of type major, minor or patch.
type Row struct {
	Repo        string // report name, for example acme-corp/payments-api
	Fork        bool   // the repo is one of the configured forks
	PackageFile string
	Name        string
	Version     string // current version
	NewVersion  string
	Type        UpdateType
}

// Tab is one of the tabs of the document.
type Tab struct {
	Rows        []Row         // sorted by repo, package file, dep, update type and versions
	Pending     []RepoPending // repos of this tab with a listed update, in caption order
	Updates     int           // listed rows, one per dep and update
	Total       int           // distinct deps in the tab, with or without listed updates
	WithUpdates int           // distinct deps with at least one listed row
	UpToDate    int           // Total minus WithUpdates
	Counts      map[UpdateType]int
}

// RepoPending counts the deps of one repo that have a listed update, each under its highest type.
type RepoPending struct {
	Repo  string
	Fork  bool
	Major int
	Minor int
	Patch int
}

// Total is the number of deps of the repo with a listed update.
func (p RepoPending) Total() int { return p.Major + p.Minor + p.Patch }

// ScanError is a problem of level 50 or more. Repo is empty for a problem of the report root.
type ScanError struct {
	Repo string
	Msg  string
}

// Summary is what the report shows. Aggregate computes it once; every presenter reads the same value.
type Summary struct {
	ReceivedAt time.Time // when the hub received the report
	Images     Tab
	Deps       Tab
	Charts     Tab
	Infra      Tab
	Repos      int           // repos in the report, with or without pending updates
	Pending    []RepoPending // repos with a listed update, in caption order
	Errors     []ScanError
}

// Aggregate computes the summary of a report received at receivedAt. forks are the repo names
// tagged as forks.
func Aggregate(rep Report, forks []string, receivedAt time.Time) Summary {
	tabs := newTabBuilders()
	for _, name := range sortedRepoNames(rep) {
		fork := slices.Contains(forks, name)
		for manager, files := range rep.Repositories[name].PackageFiles {
			for _, file := range files {
				addFileDeps(tabs, manager, name, fork, file)
			}
		}
	}
	return Summary{
		ReceivedAt: receivedAt,
		Images:     tabs.images.finish(),
		Deps:       tabs.deps.finish(),
		Charts:     tabs.charts.finish(),
		Infra:      tabs.infra.finish(),
		Repos:      len(rep.Repositories),
		Pending:    pendingByRepo(forks, tabs.images, tabs.deps, tabs.charts, tabs.infra),
		Errors:     scanErrors(rep),
	}
}

// ShortName is the last segment of a repo name: payments-api for acme-corp/payments-api.
func ShortName(repo string) string {
	return repo[strings.LastIndex(repo, "/")+1:]
}

// depKey identifies a dep in the report: the same dep may have several updates.
type depKey struct{ repo, file, name string }

// tabBuilder collects the rows and the dep identities of one tab.
type tabBuilder struct {
	deps     map[depKey]bool
	updated  map[depKey]bool
	highest  map[depKey]UpdateType // highest listed type of each dep with a listed update
	seenRows map[Row]bool
	rows     []Row
}

func newTabBuilder() *tabBuilder {
	return &tabBuilder{
		deps:     map[depKey]bool{},
		updated:  map[depKey]bool{},
		highest:  map[depKey]UpdateType{},
		seenRows: map[Row]bool{},
	}
}

// tabBuilders are the four tab builders of a summary: images, dependencies, charts and infra.
type tabBuilders struct{ images, deps, charts, infra *tabBuilder }

func newTabBuilders() *tabBuilders {
	return &tabBuilders{images: newTabBuilder(), deps: newTabBuilder(), charts: newTabBuilder(), infra: newTabBuilder()}
}

// forDep selects a tab using Renovate's manager key and datasource ID.
func (t *tabBuilders) forDep(manager string, datasource *string) *tabBuilder {
	if manager == regexManager {
		return t.infra
	}
	if datasource != nil {
		switch *datasource {
		case dockerDatasource:
			// shortcut: OCI charts use the docker datasource and remain in Images.
			return t.images
		case helmDatasource:
			return t.charts
		}
	}
	return t.deps
}

// addRow records a listed row once; exact duplicates are dropped.
func (b *tabBuilder) addRow(key depKey, row Row) {
	b.updated[key] = true
	if cur, ok := b.highest[key]; !ok || row.Type.Rank() < cur.Rank() {
		b.highest[key] = row.Type
	}
	if !b.seenRows[row] {
		b.seenRows[row] = true
		b.rows = append(b.rows, row)
	}
}

// finish sorts the rows and computes the totals and the pending repos of the tab.
func (b *tabBuilder) finish() Tab {
	slices.SortStableFunc(b.rows, compareRows)
	tab := Tab{
		Rows:        b.rows,
		Updates:     len(b.rows),
		Total:       len(b.deps),
		WithUpdates: len(b.updated),
		Counts:      map[UpdateType]int{},
	}
	tab.UpToDate = tab.Total - tab.WithUpdates
	fork := map[string]bool{}
	for _, row := range b.rows {
		tab.Counts[row.Type]++
		fork[row.Repo] = row.Fork
	}
	tab.Pending = pendingOf(b.highest, fork)
	return tab
}

// compareRows orders rows by repo, package file, dep, then major before minor before patch, then versions.
func compareRows(a, b Row) int {
	return cmp.Or(
		cmp.Compare(a.Repo, b.Repo),
		cmp.Compare(a.PackageFile, b.PackageFile),
		cmp.Compare(a.Name, b.Name),
		cmp.Compare(a.Type.Rank(), b.Type.Rank()),
		cmp.Compare(a.Version, b.Version),
		cmp.Compare(a.NewVersion, b.NewVersion),
	)
}

// addFileDeps adds the deps of one package file to their tabs.
func addFileDeps(tabs *tabBuilders, manager, repo string, fork bool, file PackageFile) {
	for i, dep := range file.Deps {
		tab := tabs.forDep(manager, dep.Datasource)
		name := firstNonNil(unknownValue, dep.DepName)
		// Unnamed deps (for example Dockerfile stage refs) are counted one by one.
		keyName := name
		if dep.DepName == nil {
			keyName = fmt.Sprintf("%s#%d", unknownValue, i)
		}
		key := depKey{repo: repo, file: file.PackageFile, name: keyName}
		tab.deps[key] = true
		base := Row{
			Repo:        repo,
			Fork:        fork,
			PackageFile: file.PackageFile,
			Name:        name,
			Version:     firstNonNil(unknownValue, dep.CurrentVersion, dep.CurrentValue),
		}
		tab.addDepRows(key, base, dep)
	}
}

// addDepRows adds one row per listed update of a dep; other update types are ignored.
func (b *tabBuilder) addDepRows(key depKey, base Row, dep Dep) {
	for _, u := range dep.Updates {
		typ := ParseUpdateType(u.UpdateType)
		if !typ.Listed() {
			continue
		}
		row := base
		row.NewVersion = firstNonNil(unknownValue, u.NewVersion, u.NewValue)
		row.Type = typ
		b.addRow(key, row)
	}
}

// pendingByRepo counts, per repo over all tabs, the deps with a listed update under their highest
// type. The result is in caption order.
func pendingByRepo(forks []string, tabs ...*tabBuilder) []RepoPending {
	highest := map[depKey]UpdateType{}
	for _, tab := range tabs {
		maps.Copy(highest, tab.highest)
	}
	fork := map[string]bool{}
	for _, name := range forks {
		fork[name] = true
	}
	return pendingOf(highest, fork)
}

// pendingOf counts, per repo, the deps with a listed update under their highest type. fork tells
// which repos are forks. The result is in caption order.
func pendingOf(highest map[depKey]UpdateType, fork map[string]bool) []RepoPending {
	byRepo := map[string]*RepoPending{}
	for key, typ := range highest {
		p := byRepo[key.repo]
		if p == nil {
			p = &RepoPending{Repo: key.repo, Fork: fork[key.repo]}
			byRepo[key.repo] = p
		}
		switch typ {
		case UpdateMajor:
			p.Major++
		case UpdateMinor:
			p.Minor++
		case UpdatePatch:
			p.Patch++
		}
	}
	pending := make([]RepoPending, 0, len(byRepo))
	for _, p := range byRepo {
		pending = append(pending, *p)
	}
	sort.Slice(pending, func(i, j int) bool { return pendingLess(pending[i], pending[j]) })
	return pending
}

// pendingLess orders the caption lines: a repo with a major first, then the larger total, then the
// short name, then the full name, so that two repos with one short name keep a fixed order.
func pendingLess(a, b RepoPending) bool {
	if (a.Major > 0) != (b.Major > 0) {
		return a.Major > 0
	}
	if a.Total() != b.Total() {
		return a.Total() > b.Total()
	}
	if ShortName(a.Repo) != ShortName(b.Repo) {
		return ShortName(a.Repo) < ShortName(b.Repo)
	}
	return a.Repo < b.Repo
}

// scanErrors lists each problem of level 50 or more: the report root's first, then each repo's, repos sorted.
func scanErrors(rep Report) []ScanError {
	var errs []ScanError
	for _, p := range rep.Problems {
		if p.Level >= errorLevel {
			errs = append(errs, ScanError{Msg: p.Msg})
		}
	}
	for _, name := range sortedRepoNames(rep) {
		for _, p := range rep.Repositories[name].Problems {
			if p.Level >= errorLevel {
				errs = append(errs, ScanError{Repo: name, Msg: p.Msg})
			}
		}
	}
	return errs
}

// sortedRepoNames returns the report's repo names in order.
func sortedRepoNames(rep Report) []string {
	names := make([]string, 0, len(rep.Repositories))
	for name := range rep.Repositories {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// firstNonNil returns the first value that is set, or def.
func firstNonNil(def string, values ...*string) string {
	for _, v := range values {
		if v != nil {
			return *v
		}
	}
	return def
}

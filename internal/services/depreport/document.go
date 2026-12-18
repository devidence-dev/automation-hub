package depreport

import (
	"bytes"
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"automation-hub/internal/messages"
)

// scanLayout is the header time of the document. It is a Go layout, not a catalog text.
const scanLayout = "2006-01-02 15:04"

// DocumentName is the file name of a report received at scannedAt: the pattern with {date}
// replaced by that day in loc, formatted with layout.
func DocumentName(scannedAt time.Time, loc *time.Location, pattern, layout string) string {
	return strings.ReplaceAll(pattern, "{date}", scannedAt.In(loc).Format(layout))
}

// DocumentPresenter renders the HTML report from the catalog and the summary.
type DocumentPresenter struct {
	cat        *messages.Catalog
	loc        *time.Location
	exportName string // file name pattern of the YAML export
	dateLayout string // Go layout of the {date} of both file names
}

// NewDocumentPresenter returns a presenter that shows the scan time in loc. The export is named by
// exportName and dateLayout, the same way as the document.
func NewDocumentPresenter(cat *messages.Catalog, loc *time.Location, exportName, dateLayout string) *DocumentPresenter {
	return &DocumentPresenter{cat: cat, loc: loc, exportName: exportName, dateLayout: dateLayout}
}

// Present returns the HTML document of the summary: the view built from the catalog, rendered by the
// ReportDocument component.
func (p *DocumentPresenter) Present(s Summary) ([]byte, error) {
	r := &renderer{cat: p.cat}
	fileName := DocumentName(s.ReceivedAt, p.loc, p.exportName, p.dateLayout)
	view := buildDocumentView(r, p.loc, s, fileName)
	if r.err != nil {
		return nil, r.err
	}
	var buf bytes.Buffer
	if err := ReportDocument(view).Render(context.Background(), &buf); err != nil {
		return nil, fmt.Errorf("render dependency report: %w", err)
	}
	return buf.Bytes(), nil
}

// documentView is the data the document components render.
type documentView struct {
	Lang      string
	Title     string
	Header    HeaderView
	Labels    chromeLabels
	RowLabels rowLabels
	Tabs      []TabView
	Errors    ErrorsView
	Export    ExportView
}

type rowLabels struct{ Current, New string }

// chromeLabels are the document-level texts rendered by the chrome components.
type chromeLabels struct {
	TabsLabel      string
	ErrorsHeading  string
	Copied         string
	CopiedBefore   string
	ThemeGroup     string
	ThemeSystem    string
	ThemeLight     string
	ThemeDark      string
	ExportButton   string
	ExportTitle    string
	ExportCopy     string
	ExportDownload string
	ExportClose    string
}

type HeaderView struct {
	ScanTimestamp string
	ScanDateTime  string
	HasExport     bool
	Labels        chromeLabels
}

type ErrorsView struct {
	Heading string
	Chip    string
	Rows    []ErrorView
}

// labelSet also carries builder-only labels for rows and update types.
type labelSet struct {
	chromeLabels
	CopyLatest     string
	CopyNewVersion string
	Current        string
	New            string
	TypePatch      string
	TypeMinor      string
	TypeMajor      string
}

// TabView is one tab of the document: its label and count badge, its panel and its repo cards.
type TabView struct {
	ID       string
	Label    string
	Count    int // listed updates, the badge of the tab
	Selected bool
	Stats    StatsView
	Summary  SummaryLine
	Groups   []RepoGroupView
}

// SummaryLine is the line under the panel: a bold part and the rest of it. The rest is empty when
// the whole line is the bold part.
type SummaryLine struct {
	Bold string
	Rest string
}

// ErrorView is one scan error of the errors card: the repo or the report root, and the message.
type ErrorView struct {
	Where string
	Msg   string
}

// tabSpec is what the builder needs to know about one tab before it reads its totals.
type tabSpec struct {
	ID          string
	LabelKey    string
	EyebrowKey  string
	RestKey     string
	RestOneKey  string
	UpToDateKey string
	Images      bool
	Selected    bool
}

// docBuilder builds the view of the document. It reads the catalog through r.
type docBuilder struct {
	r      *renderer
	labels labelSet
}

// buildDocumentView builds the view. The dependencies tab comes first and is selected; the images
// tab is second, charts third and infra fourth. fileName is the download name of the export.
func buildDocumentView(r *renderer, loc *time.Location, s Summary, fileName string) documentView {
	b := &docBuilder{r: r, labels: newLabels(r)}
	scanAt := s.ReceivedAt.In(loc)
	scanTimestamp := scanAt.Format(scanLayout) + " " + loc.String()
	deps := b.tab(tabSpec{ID: "deps", LabelKey: KeyDocTabDeps, EyebrowKey: KeyDocEyebrowDeps, RestKey: KeyDocStatusUpdatesRest, RestOneKey: KeyDocStatusUpdatesRest1, UpToDateKey: KeyDocStatusUpToDate, Selected: true}, s.Deps)
	images := b.tab(tabSpec{ID: "images", LabelKey: KeyDocTabImages, EyebrowKey: KeyDocEyebrowImages, RestKey: KeyDocStatusImagesRest, RestOneKey: KeyDocStatusImagesRest1, UpToDateKey: KeyDocStatusImagesUpTo, Images: true}, s.Images)
	charts := b.tab(tabSpec{ID: "charts", LabelKey: KeyDocTabCharts, EyebrowKey: KeyDocEyebrowCharts, RestKey: KeyDocStatusChartsRest, RestOneKey: KeyDocStatusChartsRest1, UpToDateKey: KeyDocStatusChartsUpTo}, s.Charts)
	infra := b.tab(tabSpec{ID: "infra", LabelKey: KeyDocTabInfra, EyebrowKey: KeyDocEyebrowInfra, RestKey: KeyDocStatusInfraRest, RestOneKey: KeyDocStatusInfraRest1, UpToDateKey: KeyDocStatusInfraUpTo}, s.Infra)
	export := buildExport(scanTimestamp, fileName, images, deps, charts, infra)
	return documentView{
		Lang:      r.text(KeyLang, nil),
		Title:     r.text(KeyDocTitle, nil),
		Header:    HeaderView{ScanTimestamp: scanTimestamp, ScanDateTime: scanAt.Format(time.RFC3339), HasExport: len(export.Sections) > 0, Labels: b.labels.chromeLabels},
		Labels:    b.labels.chromeLabels,
		RowLabels: rowLabels{Current: b.labels.Current, New: b.labels.New},
		Tabs:      []TabView{deps, images, charts, infra},
		Errors:    ErrorsView{Heading: b.labels.ErrorsHeading, Chip: b.errorsChip(len(s.Errors)), Rows: b.errorRows(s.Errors)},
		Export:    export,
	}
}

func newLabels(r *renderer) labelSet {
	return labelSet{
		chromeLabels: chromeLabels{
			TabsLabel:      r.text(KeyDocTabsLabel, nil),
			ErrorsHeading:  r.text(KeyErrorsHeading, nil),
			Copied:         r.text(KeyCopyCopied, nil),
			CopiedBefore:   r.text(KeyCopyCopiedBefore, nil),
			ThemeGroup:     r.text(KeyDocThemeGroup, nil),
			ThemeSystem:    r.text(KeyDocThemeSystem, nil),
			ThemeLight:     r.text(KeyDocThemeLight, nil),
			ThemeDark:      r.text(KeyDocThemeDark, nil),
			ExportButton:   r.text(KeyDocExportButton, nil),
			ExportTitle:    r.text(KeyDocExportTitle, nil),
			ExportCopy:     r.text(KeyDocExportCopy, nil),
			ExportDownload: r.text(KeyDocExportDownload, nil),
			ExportClose:    r.text(KeyDocExportClose, nil),
		},
		CopyLatest:     r.text(KeyCopyLatestImage, nil),
		CopyNewVersion: r.text(KeyCopyNewVersion, nil),
		Current:        r.text(KeyColCurrent, nil),
		New:            r.text(KeyColNew, nil),
		TypePatch:      r.text(KeyDocTypePatch, nil),
		TypeMinor:      r.text(KeyDocTypeMinor, nil),
		TypeMajor:      r.text(KeyDocTypeMajor, nil),
	}
}

// typeName is the catalog name of an update type, as the legend and the row chips show it.
func (l labelSet) typeName(t UpdateType) string {
	switch t {
	case UpdateMajor:
		return l.TypeMajor
	case UpdateMinor:
		return l.TypeMinor
	case UpdatePatch:
		return l.TypePatch
	default:
		return ""
	}
}

// tab builds one tab from its spec and its totals. The rows are already sorted.
func (b *docBuilder) tab(spec tabSpec, tab Tab) TabView {
	return TabView{
		ID:       spec.ID,
		Label:    b.r.text(spec.LabelKey, nil),
		Count:    tab.Updates,
		Selected: spec.Selected,
		Stats:    b.stats(spec, tab),
		Summary:  b.summary(spec, tab),
		Groups:   groupTab(b.r, tab, b.labels, spec.Images),
	}
}

// stats builds the panel of a tab: its eyebrow, the listed updates, the sub line, the bar and the legend.
func (b *docBuilder) stats(spec tabSpec, tab Tab) StatsView {
	return StatsView{
		Eyebrow:  b.r.text(spec.EyebrowKey, nil),
		Big:      strconv.Itoa(tab.Updates),
		Sub:      b.r.text(KeyDocPanelSub, map[string]string{"total": strconv.Itoa(tab.Total), "up_to_date": strconv.Itoa(tab.UpToDate)}),
		Segments: segmentsOf(tab),
		Legend:   legendOf(tab, b.labels),
	}
}

// summary is the line under the panel. With listed updates the bold part holds the count of updates
// and the rest the count of dependencies (or images); when everything is up to date the bold part is
// the up-to-date text of the tab.
func (b *docBuilder) summary(spec tabSpec, tab Tab) SummaryLine {
	if tab.Updates == 0 {
		return SummaryLine{Bold: b.r.text(spec.UpToDateKey, nil)}
	}
	vars := map[string]string{"updates": strconv.Itoa(tab.Updates), "deps": strconv.Itoa(tab.WithUpdates)}
	bold := pick(tab.Updates == 1, KeyDocStatusUpdatesBold1, KeyDocStatusUpdatesBold)
	rest := pick(tab.WithUpdates == 1, spec.RestOneKey, spec.RestKey)
	return SummaryLine{Bold: b.r.text(bold, vars), Rest: b.r.text(rest, vars)}
}

// pick returns one of two catalog keys: one when the count is 1, the other otherwise.
func pick(one bool, oneKey, manyKey string) string {
	if one {
		return oneKey
	}
	return manyKey
}

// errorRows lists the scan errors. The report root is named by its own catalog text.
func (b *docBuilder) errorRows(errs []ScanError) []ErrorView {
	root := b.r.text(KeyErrorsRoot, nil)
	rows := make([]ErrorView, 0, len(errs))
	for _, e := range errs {
		where := e.Repo
		if where == "" {
			where = root
		}
		rows = append(rows, ErrorView{Where: where, Msg: e.Msg})
	}
	return rows
}

// errorsChip is the count of the errors card, or empty when there are no errors.
func (b *docBuilder) errorsChip(n int) string {
	if n == 0 {
		return ""
	}
	key := pick(n == 1, KeyErrorsCountOne, KeyErrorsCount)
	return b.r.text(key, map[string]string{"count": strconv.Itoa(n)})
}

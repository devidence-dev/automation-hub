// Package depreport turns the Renovate report of the dependency-report Job into the Telegram
// caption, the HTML document and the failure message. Parsing, aggregation, presentation and
// delivery are separate steps.
package depreport

// Catalog keys of the texts this package shows. Each one exists in internal/messages/default.yaml.
const (
	KeyLang                  = "lang"
	KeyFailureTitle          = "failure.title"
	KeyForkTagCaption        = "fork.tag_caption"
	KeyForkTagDocument       = "fork.tag_document"
	KeyCaptionHeader         = "caption.header"
	KeyCaptionAllUpToDate    = "caption.all_up_to_date"
	KeyCaptionReposUpToDate  = "caption.repos_up_to_date"
	KeyCaptionMoreRepos      = "caption.more_repos"
	KeyCaptionRepoLine       = "caption.repo_line"
	KeyCaptionStats          = "caption.stats"
	KeyCaptionTabs           = "caption.tabs"
	KeyCaptionCharts         = "caption.charts"
	KeyCaptionInfra          = "caption.infra"
	KeyCaptionErrors         = "caption.errors"
	KeyCaptionEmojiMajor     = "caption.emoji.major"
	KeyCaptionEmojiOther     = "caption.emoji.other"
	KeyCountMajor            = "counts.major"
	KeyCountMinor            = "counts.minor"
	KeyCountPatch            = "counts.patch"
	KeyCountSeparator        = "counts.separator"
	KeyDocTitle              = "document.title"
	KeyDocBrand              = "document.brand"
	KeyDocTabsLabel          = "document.tabs.label"
	KeyDocTabImages          = "document.tab.images"
	KeyDocTabDeps            = "document.tab.deps"
	KeyDocTabCharts          = "document.tab.charts"
	KeyDocTabInfra           = "document.tab.infra"
	KeyDocTotal              = "document.total"
	KeyDocPending            = "document.pending"
	KeyDocUpToDate           = "document.up_to_date"
	KeyDocDistribution       = "document.distribution"
	KeyDocStatusUpdatesBold  = "document.status.updates_bold"
	KeyDocStatusUpdatesRest  = "document.status.updates_rest"
	KeyDocStatusUpToDate     = "document.status.up_to_date"
	KeyDocAvailable          = "document.available" // unused, see default.yaml
	KeyDocSummaryEmojiMajor  = "document.summary.emoji.major"
	KeyDocSummaryEmojiMinor  = "document.summary.emoji.minor"
	KeyDocSummaryEmojiPatch  = "document.summary.emoji.patch"
	KeyDocSummaryCounter     = "document.summary.counter"
	KeyDocEyebrowDeps        = "document.eyebrow.deps"
	KeyDocEyebrowImages      = "document.eyebrow.images"
	KeyDocEyebrowCharts      = "document.eyebrow.charts"
	KeyDocEyebrowInfra       = "document.eyebrow.infra"
	KeyDocPanelSub           = "document.panel.sub"
	KeyDocStatusUpdatesBold1 = "document.status.updates_bold_one"
	KeyDocStatusUpdatesRest1 = "document.status.updates_rest_one"
	KeyDocStatusImagesRest   = "document.status.images_rest"
	KeyDocStatusImagesRest1  = "document.status.images_rest_one"
	KeyDocStatusImagesUpTo   = "document.status.images_up_to_date"
	KeyDocStatusChartsRest   = "document.status.charts_rest"
	KeyDocStatusInfraRest    = "document.status.infra_rest"
	KeyDocStatusChartsRest1  = "document.status.charts_rest_one"
	KeyDocStatusInfraRest1   = "document.status.infra_rest_one"
	KeyDocStatusChartsUpTo   = "document.status.charts_up_to_date"
	KeyDocStatusInfraUpTo    = "document.status.infra_up_to_date"
	KeyDocTypePatch          = "document.type.patch"
	KeyDocTypeMinor          = "document.type.minor"
	KeyDocTypeMajor          = "document.type.major"
	KeyDocThemeGroup         = "document.theme.group"
	KeyDocThemeSystem        = "document.theme.system"
	KeyDocThemeLight         = "document.theme.light"
	KeyDocThemeDark          = "document.theme.dark"
	KeyDocExportButton       = "document.export.button"
	KeyDocExportTitle        = "document.export.title"
	KeyDocExportCopy         = "document.export.copy"
	KeyDocExportDownload     = "document.export.download"
	KeyDocExportClose        = "document.export.close"
	KeyColPackageFile        = "document.columns.package_file"
	KeyColRepository         = "document.columns.repository"
	KeyColCurrentImage       = "document.columns.current_image"
	KeyColLatestImage        = "document.columns.latest_image"
	KeyColDependency         = "document.columns.dependency"
	KeyColCurrent            = "document.columns.current"
	KeyColNew                = "document.columns.new"
	KeyColType               = "document.columns.type"
	KeyCopyCurrentImage      = "document.copy.current_image" // unused: kept so that overrides validate
	KeyCopyLatestImage       = "document.copy.latest_image"
	KeyCopyCopied            = "document.copy.copied"
	KeyCopyCopiedBefore      = "document.copy.copied_before"
	KeyCopyNewVersion        = "document.copy.new_version"
	KeyErrorsHeading         = "document.errors.heading"
	KeyErrorsRoot            = "document.errors.root"
	KeyErrorsItem            = "document.errors.item"
	KeyErrorsCount           = "document.errors.count"
	KeyErrorsCountOne        = "document.errors.count_one"
)

// placeholderNames are the placeholders the code fills. A catalog text may use only these.
var placeholderNames = []string{
	"charts", "count", "counts", "current", "date", "deps", "emoji", "exit", "images", "infra", "msg",
	"name", "packages", "pod", "total", "up_to_date", "updated", "updates", "where",
}

// allKeys lists every key constant above; tests check it against the default catalog.
var allKeys = []string{
	KeyLang, KeyFailureTitle, KeyForkTagCaption, KeyForkTagDocument,
	KeyCaptionHeader, KeyCaptionAllUpToDate, KeyCaptionReposUpToDate, KeyCaptionMoreRepos,
	KeyCaptionRepoLine, KeyCaptionStats, KeyCaptionTabs, KeyCaptionCharts, KeyCaptionInfra, KeyCaptionErrors,
	KeyCaptionEmojiMajor, KeyCaptionEmojiOther,
	KeyCountMajor, KeyCountMinor, KeyCountPatch, KeyCountSeparator,
	KeyDocTitle, KeyDocBrand, KeyDocTabsLabel, KeyDocTabImages, KeyDocTabDeps, KeyDocTabCharts, KeyDocTabInfra, KeyDocTotal, KeyDocPending,
	KeyDocUpToDate, KeyDocDistribution, KeyDocStatusUpdatesBold, KeyDocStatusUpdatesRest, KeyDocStatusUpToDate, KeyDocAvailable,
	KeyDocSummaryEmojiMajor, KeyDocSummaryEmojiMinor, KeyDocSummaryEmojiPatch, KeyDocSummaryCounter,
	KeyColPackageFile, KeyColRepository, KeyColCurrentImage, KeyColLatestImage, KeyColDependency,
	KeyColCurrent, KeyColNew, KeyColType,
	KeyCopyCurrentImage, KeyCopyLatestImage, KeyCopyCopied, KeyCopyCopiedBefore, KeyCopyNewVersion,
	KeyErrorsHeading, KeyErrorsRoot, KeyErrorsItem, KeyErrorsCount, KeyErrorsCountOne,
	KeyDocEyebrowDeps, KeyDocEyebrowImages, KeyDocEyebrowCharts, KeyDocEyebrowInfra, KeyDocPanelSub,
	KeyDocStatusUpdatesBold1, KeyDocStatusUpdatesRest1, KeyDocStatusImagesRest, KeyDocStatusImagesRest1, KeyDocStatusImagesUpTo,
	KeyDocStatusChartsRest, KeyDocStatusInfraRest, KeyDocStatusChartsRest1, KeyDocStatusInfraRest1, KeyDocStatusChartsUpTo, KeyDocStatusInfraUpTo,
	KeyDocTypePatch, KeyDocTypeMinor, KeyDocTypeMajor,
	KeyDocThemeGroup, KeyDocThemeSystem, KeyDocThemeLight, KeyDocThemeDark,
	KeyDocExportButton, KeyDocExportTitle, KeyDocExportCopy, KeyDocExportDownload, KeyDocExportClose,
}

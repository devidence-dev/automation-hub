package messages

import (
	"strings"
	"testing"
)

func mustLoad(t *testing.T, overrides map[string]any) *Catalog {
	t.Helper()
	cat, err := Load(overrides)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	return cat
}

func TestLoadNestedOverride(t *testing.T) {
	defaults := mustLoad(t, nil)
	cat := mustLoad(t, map[string]any{"caption": map[string]any{"header": "🔔 <b>Deps</b> · {date}"}})

	if got, _ := cat.Lookup("caption.header"); got != "🔔 <b>Deps</b> · {date}" {
		t.Errorf("caption.header = %q", got)
	}
	for _, key := range defaults.Keys() {
		if key == "caption.header" {
			continue
		}
		want, _ := defaults.Lookup(key)
		if got, _ := cat.Lookup(key); got != want {
			t.Errorf("%s = %q, want the default %q", key, got, want)
		}
	}
}

func TestDefaultLangIsEnglish(t *testing.T) {
	if got, _ := mustLoad(t, nil).Lookup("lang"); got != "en" {
		t.Errorf("default lang = %q, want en", got)
	}
}

func TestLoadLangOverrideKeepsLabels(t *testing.T) {
	defaults := mustLoad(t, nil)
	cat := mustLoad(t, map[string]any{"lang": "es"})

	if got, _ := cat.Lookup("lang"); got != "es" {
		t.Errorf("lang = %q, want es", got)
	}
	for _, key := range defaults.Keys() {
		if key == "lang" {
			continue
		}
		want, _ := defaults.Lookup(key)
		if got, _ := cat.Lookup(key); got != want {
			t.Errorf("%s = %q, want the English default %q", key, got, want)
		}
	}
}

func TestLoadRejectsUnknownKey(t *testing.T) {
	_, err := Load(map[string]any{"caption": map[string]any{"headr": "x"}})
	if err == nil || !strings.Contains(err.Error(), "caption.headr") {
		t.Errorf("Load() error = %v, want one naming caption.headr", err)
	}
}

func TestLoadRejectsDroppedPlaceholder(t *testing.T) {
	_, err := Load(map[string]any{"caption": map[string]any{"more_repos": "… más"}})
	if err == nil || !strings.Contains(err.Error(), "caption.more_repos") || !strings.Contains(err.Error(), "{count}") {
		t.Errorf("Load() error = %v, want one naming caption.more_repos and {count}", err)
	}
}

func TestLoadRejectsAddedPlaceholder(t *testing.T) {
	_, err := Load(map[string]any{"caption": map[string]any{"errors": "⚠️ {count} {extra}"}})
	if err == nil || !strings.Contains(err.Error(), "{extra}") {
		t.Errorf("Load() error = %v, want one naming {extra}", err)
	}
}

func TestLoadRejectsMapWhereTextExpected(t *testing.T) {
	tests := []struct {
		name      string
		overrides map[string]any
		wantKey   string
	}{
		{name: "map under a text", overrides: map[string]any{"fork": map[string]any{"tag_caption": map[string]any{"x": "y"}}}, wantKey: "fork.tag_caption"},
		{name: "text where a group is expected", overrides: map[string]any{"caption": "Dependency report"}, wantKey: "caption"},
		{name: "number where a text is expected", overrides: map[string]any{"lang": 5}, wantKey: "lang"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(tt.overrides)
			if err == nil || !strings.Contains(err.Error(), tt.wantKey) {
				t.Errorf("Load() error = %v, want one naming %s", err, tt.wantKey)
			}
		})
	}
}

func TestLoadRejectsInvalidDefaults(t *testing.T) {
	if _, err := load([]byte("a: [unclosed"), nil); err == nil {
		t.Error("load() accepted invalid YAML")
	}
	if _, err := load([]byte("a:\n  b: 1\n"), nil); err == nil || !strings.Contains(err.Error(), "a.b") {
		t.Errorf("load() error = %v, want one naming a.b", err)
	}
}

func TestRenderFillsPlaceholders(t *testing.T) {
	cat := mustLoad(t, nil)
	got, err := cat.Render("caption.header", map[string]string{"date": "2026-10-12"})
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	if want := "📦 <b>Dependency report</b> · 2026-10-12"; got != want {
		t.Errorf("Render() = %q, want %q", got, want)
	}
}

func TestRenderMissingValueErrors(t *testing.T) {
	cat := mustLoad(t, nil)
	if _, err := cat.Render("caption.header", nil); err == nil || !strings.Contains(err.Error(), "{date}") {
		t.Errorf("Render() error = %v, want one naming {date}", err)
	}
}

func TestRenderUnknownKeyErrors(t *testing.T) {
	cat := mustLoad(t, nil)
	if _, err := cat.Render("caption.headr", nil); err == nil {
		t.Error("Render() accepted an unknown key")
	}
}

func TestRenderKeepsValuesWhole(t *testing.T) {
	// A value that looks like a placeholder is inserted as written, not filled again.
	cat := mustLoad(t, nil)
	got, err := cat.Render("caption.header", map[string]string{"date": "{count}"})
	if err != nil || got != "📦 <b>Dependency report</b> · {count}" {
		t.Errorf("Render() = %q, %v", got, err)
	}
}

func TestTorrentCardOverride(t *testing.T) {
	cat := mustLoad(t, map[string]any{"torrent": map[string]any{"card": map[string]any{"tags": "Tags: {tags}"}}})
	got, err := cat.Render("torrent.card.tags", map[string]string{"tags": "4k"})
	if err != nil || got != "Tags: 4k" {
		t.Fatalf("render %q: %v", got, err)
	}
}

func TestTorrentCardTexts(t *testing.T) {
	cat := mustLoad(t, nil)
	tests := []struct {
		key  string
		vars map[string]string
		want string
	}{
		{key: "torrent.card.imdb_url", vars: map[string]string{"id": "tt1756855"}, want: "https://www.imdb.com/title/tt1756855/"},
		{key: "torrent.card.title_linked", vars: map[string]string{"url": "https://www.imdb.com/title/tt1/", "title": "Tom"}, want: `<a href="https://www.imdb.com/title/tt1/"><b>Tom</b></a>`},
		{key: "torrent.card.imdb_votes", vars: map[string]string{"votes": "12,345"}, want: " (12,345 votes)"},
		{key: "torrent.card.metacritic", vars: map[string]string{"rating": "62/100"}, want: "Ⓜ️ Metacritic: 62/100"},
		{key: "torrent.card.director", vars: map[string]string{"director": "Dave Green"}, want: "🎬 Director: Dave Green"},
		{key: "torrent.card.cast", vars: map[string]string{"cast": "A, B"}, want: "👥 Cast: A, B"},
		{key: "torrent.card.plot", vars: map[string]string{"plot": "Short."}, want: "<blockquote expandable>Short.</blockquote>"},
		{key: "torrent.card.plot_truncated", vars: map[string]string{"text": "Short"}, want: "Short…"},
		{key: "torrent.card.button", want: "Open on IMDb"},
	}
	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			got, err := cat.Render(tt.key, tt.vars)
			if err != nil || got != tt.want {
				t.Errorf("Render(%s) = %q, %v; want %q", tt.key, got, err, tt.want)
			}
		})
	}
}

func TestTorrentCardButtonOverride(t *testing.T) {
	cat := mustLoad(t, map[string]any{"torrent": map[string]any{"card": map[string]any{"button": "Ver en IMDb"}}})
	got, err := cat.Render("torrent.card.button", nil)
	if err != nil || got != "Ver en IMDb" {
		t.Fatalf("render %q: %v", got, err)
	}
}

func TestTorrentCardLinkKeyRemoved(t *testing.T) {
	if _, ok := mustLoad(t, nil).Lookup("torrent.card.link"); ok {
		t.Error("torrent.card.link is still a default key")
	}
	_, err := Load(map[string]any{"torrent": map[string]any{"card": map[string]any{"link": "x"}}})
	if err == nil || !strings.Contains(err.Error(), "torrent.card.link") {
		t.Errorf("Load() error = %v, want one naming torrent.card.link", err)
	}
}

func TestEmailRoutingSyncTexts(t *testing.T) {
	cat := mustLoad(t, nil)
	tests := []struct {
		key  string
		vars map[string]string
		want string
	}{
		{key: "email_routing_sync.created_header", vars: map[string]string{"count": "2"}, want: "📧 <b>Email Routing destinations created</b> (2)"},
		{key: "email_routing_sync.created_item", vars: map[string]string{"email": "a@example.com"}, want: "• <code>a@example.com</code>"},
		{key: "email_routing_sync.more_items", vars: map[string]string{"count": "3"}, want: "… and 3 more"},
		{key: "email_routing_sync.created_footer", want: "Users must open the verification link sent by Cloudflare."},
		{key: "email_routing_sync.limit_warning", vars: map[string]string{"total": "185", "limit": "200"}, want: "⚠️ Approaching Cloudflare destination limit: 185/200 addresses used."},
		{key: "email_routing_sync.failed", vars: map[string]string{"stage": "lldap"}, want: "❌ <b>Email Routing sync failed</b> (lldap). Check the hub logs."},
	}
	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			got, err := cat.Render(tt.key, tt.vars)
			if err != nil || got != tt.want {
				t.Errorf("Render(%s) = %q, %v; want %q", tt.key, got, err, tt.want)
			}
		})
	}
}

func TestWatchAndMenuTexts(t *testing.T) {
	cat := mustLoad(t, nil)
	watchVars := map[string]string{
		"namespace":     "internal-apps",
		"deployment":    "automation-hub",
		"revision":      "8",
		"images":        "v1.2.3",
		"causes":        "",
		"origin_line":   "",
		"duration_line": "",
	}
	timeoutVars := map[string]string{
		"namespace":   "internal-apps",
		"deployment":  "automation-hub",
		"revision":    "8",
		"images":      "v1.2.3",
		"causes":      "",
		"origin_line": "",
		"timeout":     "10m0s",
	}
	tests := []struct {
		key  string
		vars map[string]string
		want string
	}{
		{key: "watch.started", vars: watchVars, want: "🔄 <b>Rollout started</b> · <code>internal-apps/automation-hub</code> (rev 8)\n🏷️ v1.2.3"},
		{key: "watch.completed", vars: watchVars, want: "✅ <b>Rollout completed</b> · <code>internal-apps/automation-hub</code> (rev 8)\n🏷️ v1.2.3"},
		{key: "watch.failed", vars: watchVars, want: "❌ <b>Rollout failed</b> · <code>internal-apps/automation-hub</code> (rev 8)\n🏷️ v1.2.3"},
		{key: "watch.timed_out", vars: timeoutVars, want: "⏱️ <b>Rollout timed out</b> after 10m0s · <code>internal-apps/automation-hub</code> (rev 8)\n🏷️ v1.2.3"},
		{key: "menu.title", want: "🔄 Select a namespace:"},
		{key: "menu.confirm", vars: map[string]string{"namespace": "infrastructure", "deployment": "github-runner"}, want: "⚠️ Restart infrastructure/github-runner?"},
		{key: "menu.cancelled", want: "❎ Restart cancelled."},
		{key: "menu.empty", want: "ℹ️ No Deployments found in the allowed namespaces."},
		{key: "menu.expired", want: "⏳ This menu action has expired. Run the command again."},
		{key: "menu.unauthorized", want: "🚫 You are not authorized to run this command."},
		{key: "menu.failed", want: "❌ Failed to load Deployments. Check the hub logs or try again later."},
		{key: "menu.page", vars: map[string]string{"page": "1", "total": "5"}, want: "Page 1 of 5"},
	}
	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			assertRender(t, cat, tt.key, tt.vars, tt.want)
		})
	}
}

func assertRender(t *testing.T, cat *Catalog, key string, vars map[string]string, want string) {
	t.Helper()
	got, err := cat.Render(key, vars)
	if err != nil || got != want {
		t.Errorf("Render(%s) = %q, %v; want %q", key, got, err, want)
	}
}

func TestCatalogRejectsUnknownPlaceholder(t *testing.T) {
	tests := []struct {
		name      string
		overrides map[string]any
		wantKey   string
		wantPH    string
	}{
		{
			name: "watch.completed with {pod}",
			overrides: map[string]any{
				"watch": map[string]any{
					"completed": "✅ {namespace}/{deployment} rev {revision} {images}{causes}{origin_line}{duration_line} {pod}",
				},
			},
			wantKey: "watch.completed",
			wantPH:  "{pod}",
		},
		{
			name: "menu.page with {extra}",
			overrides: map[string]any{
				"menu": map[string]any{
					"page": "Page {page} of {total} {extra}",
				},
			},
			wantKey: "menu.page",
			wantPH:  "{extra}",
		},
		{
			name: "watch.summary.completed with {pod}",
			overrides: map[string]any{
				"watch": map[string]any{
					"summary": map[string]any{
						"completed": "OK {target}{changes_part}{duration_part} {pod}",
					},
				},
			},
			wantKey: "watch.summary.completed",
			wantPH:  "{pod}",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertOverrideErr(t, tt.overrides, tt.wantKey, tt.wantPH)
		})
	}
}

func assertOverrideErr(t *testing.T, overrides map[string]any, wantKey, wantPH string) {
	t.Helper()
	_, err := Load(overrides)
	if err == nil || !strings.Contains(err.Error(), wantKey) || !strings.Contains(err.Error(), wantPH) {
		t.Errorf("Load() error = %v, want one naming %s and %s", err, wantKey, wantPH)
	}
}

func TestMenuCatalogKeys(t *testing.T) {
	cat := mustLoad(t, nil)
	tests := []struct {
		key  string
		vars map[string]string
		want string
	}{
		{key: "menu.title", want: "🔄 Select a namespace:"},
		{key: "menu.deployments", vars: map[string]string{"namespace": "internal-apps"}, want: "🔄 Select a Deployment in internal-apps:"},
		{key: "menu.namespace_button", vars: map[string]string{"namespace": "internal-apps", "count": "3"}, want: "internal-apps (3)"},
		{key: "menu.button_prev", want: "⬅️ Previous"},
		{key: "menu.button_next", want: "Next ➡️"},
		{key: "menu.button_yes", want: "✅ Yes"},
		{key: "menu.button_cancel", want: "❌ Cancel"},
		{key: "menu.button_back", want: "⬅️ Back"},
	}
	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			assertRender(t, cat, tt.key, tt.vars, tt.want)
		})
	}

	t.Run("menu.deployments override with {pod} rejected", func(t *testing.T) {
		assertOverrideErr(t, map[string]any{
			"menu": map[string]any{"deployments": "{namespace} {pod}"},
		}, "menu.deployments", "{pod}")
	})

	t.Run("menu.deployments render with {pod} rejected by Catalog.Render", func(t *testing.T) {
		custom := &Catalog{texts: map[string]string{"menu.deployments": "🔄 {namespace} {pod}"}}
		_, err := custom.Render("menu.deployments", map[string]string{"namespace": "internal-apps"})
		if err == nil || !strings.Contains(err.Error(), "{pod}") {
			t.Errorf("Render() error = %v, want one naming {pod}", err)
		}
	})
}

func TestWatchTemplatesWithLines(t *testing.T) {
	cat := mustLoad(t, nil)
	originLine, err := cat.Render("watch.origin_line", map[string]string{"origin": "Telegram /restart by @px1"})
	if err != nil {
		t.Fatalf("render origin_line: %v", err)
	}
	readyLine, err := cat.Render("watch.duration_ready_line", map[string]string{"duration": "12s"})
	if err != nil {
		t.Fatalf("render duration_ready_line: %v", err)
	}
	failedLine, err := cat.Render("watch.duration_failed_line", map[string]string{"duration": "3m0s"})
	if err != nil {
		t.Fatalf("render duration_failed_line: %v", err)
	}

	tests := []struct {
		name string
		key  string
		vars map[string]string
		want string
	}{
		{
			name: "restart.requested renders code target",
			key:  "restart.requested",
			vars: map[string]string{"target": "infrastructure/github-runner"},
			want: "🔄 Restart requested · <code>infrastructure/github-runner</code>",
		},
		{
			name: "origin.command",
			key:  "origin.command",
			vars: map[string]string{"command": "restart_runner"},
			want: "Telegram /restart_runner",
		},
		{
			name: "origin.command_user",
			key:  "origin.command_user",
			vars: map[string]string{"command": "restart", "user": "@px1"},
			want: "Telegram /restart by @px1",
		},
		{
			name: "watch.started without lines",
			key:  "watch.started",
			vars: map[string]string{"namespace": "ns", "deployment": "app", "revision": "8", "images": "v1", "causes": "", "origin_line": ""},
			want: "🔄 <b>Rollout started</b> · <code>ns/app</code> (rev 8)\n🏷️ v1",
		},
		{
			name: "watch.started with origin line",
			key:  "watch.started",
			vars: map[string]string{"namespace": "ns", "deployment": "app", "revision": "8", "images": "v1", "causes": "", "origin_line": originLine},
			want: "🔄 <b>Rollout started</b> · <code>ns/app</code> (rev 8)\n🏷️ v1\n👤 Telegram /restart by @px1",
		},
		{
			name: "watch.completed without lines",
			key:  "watch.completed",
			vars: map[string]string{"namespace": "ns", "deployment": "app", "revision": "8", "images": "v1", "causes": "", "origin_line": "", "duration_line": ""},
			want: "✅ <b>Rollout completed</b> · <code>ns/app</code> (rev 8)\n🏷️ v1",
		},
		{
			name: "watch.completed with origin and duration lines",
			key:  "watch.completed",
			vars: map[string]string{"namespace": "ns", "deployment": "app", "revision": "8", "images": "v1", "causes": "", "origin_line": originLine, "duration_line": readyLine},
			want: "✅ <b>Rollout completed</b> · <code>ns/app</code> (rev 8)\n🏷️ v1\n👤 Telegram /restart by @px1\n⏱️ ready in 12s",
		},
		{
			name: "watch.failed without lines",
			key:  "watch.failed",
			vars: map[string]string{"namespace": "ns", "deployment": "app", "revision": "5", "images": "v1", "causes": "", "origin_line": "", "duration_line": ""},
			want: "❌ <b>Rollout failed</b> · <code>ns/app</code> (rev 5)\n🏷️ v1",
		},
		{
			name: "watch.failed with origin and duration lines",
			key:  "watch.failed",
			vars: map[string]string{"namespace": "ns", "deployment": "app", "revision": "5", "images": "v1", "causes": "", "origin_line": originLine, "duration_line": failedLine},
			want: "❌ <b>Rollout failed</b> · <code>ns/app</code> (rev 5)\n🏷️ v1\n👤 Telegram /restart by @px1\n⏱️ failed after 3m0s",
		},
		{
			name: "watch.timed_out without lines",
			key:  "watch.timed_out",
			vars: map[string]string{"namespace": "ns", "deployment": "app", "revision": "8", "images": "v1", "causes": "", "origin_line": "", "timeout": "10m0s"},
			want: "⏱️ <b>Rollout timed out</b> after 10m0s · <code>ns/app</code> (rev 8)\n🏷️ v1",
		},
		{
			name: "watch.timed_out with origin line",
			key:  "watch.timed_out",
			vars: map[string]string{"namespace": "ns", "deployment": "app", "revision": "8", "images": "v1", "causes": "", "origin_line": originLine, "timeout": "10m0s"},
			want: "⏱️ <b>Rollout timed out</b> after 10m0s · <code>ns/app</code> (rev 8)\n🏷️ v1\n👤 Telegram /restart by @px1",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertRender(t, cat, tt.key, tt.vars, tt.want)
		})
	}

	t.Run("watch.started with {pod} rejected", func(t *testing.T) {
		assertOverrideErr(t, map[string]any{
			"watch": map[string]any{"started": "{namespace}/{deployment} {revision} {images}{causes}{origin_line} {pod}"},
		}, "watch.started", "{pod}")
	})
}

func TestWatchCauseKeys(t *testing.T) {
	cat := mustLoad(t, nil)
	restartCause, err := cat.Render("watch.cause_restart", nil)
	if err != nil {
		t.Fatalf("render cause_restart: %v", err)
	}

	tests := []struct {
		name string
		key  string
		vars map[string]string
		want string
	}{
		{name: "watch.image_tag", key: "watch.image_tag", vars: map[string]string{"tag": "1.3.0"}, want: "1.3.0"},
		{name: "watch.image_change", key: "watch.image_change", vars: map[string]string{"old": "1.2.0", "new": "1.3.0"}, want: "1.2.0 → 1.3.0"},
		{name: "watch.image_separator", key: "watch.image_separator", want: ", "},
		{name: "watch.cause_restart", key: "watch.cause_restart", want: "\n🔁 Restart"},
		{name: "watch.cause_scaled", key: "watch.cause_scaled", vars: map[string]string{"from": "2", "to": "3"}, want: "\n📈 Scaled 2 → 3"},
		{name: "watch.cause_template", key: "watch.cause_template", want: "\n🧩 Pod template changed"},
		{
			name: "watch.started with causes",
			key:  "watch.started",
			vars: map[string]string{"namespace": "ns", "deployment": "app", "revision": "8", "images": "1.2.0 → 1.3.0", "causes": restartCause, "origin_line": ""},
			want: "🔄 <b>Rollout started</b> · <code>ns/app</code> (rev 8)\n🏷️ 1.2.0 → 1.3.0\n🔁 Restart",
		},
		{
			name: "watch.completed with causes",
			key:  "watch.completed",
			vars: map[string]string{"namespace": "ns", "deployment": "app", "revision": "8", "images": "1.2.0 → 1.3.0", "causes": restartCause, "origin_line": "", "duration_line": ""},
			want: "✅ <b>Rollout completed</b> · <code>ns/app</code> (rev 8)\n🏷️ 1.2.0 → 1.3.0\n🔁 Restart",
		},
		{
			name: "watch.failed with causes",
			key:  "watch.failed",
			vars: map[string]string{"namespace": "ns", "deployment": "app", "revision": "8", "images": "1.2.0 → 1.3.0", "causes": restartCause, "origin_line": "", "duration_line": ""},
			want: "❌ <b>Rollout failed</b> · <code>ns/app</code> (rev 8)\n🏷️ 1.2.0 → 1.3.0\n🔁 Restart",
		},
		{
			name: "watch.timed_out with causes",
			key:  "watch.timed_out",
			vars: map[string]string{"namespace": "ns", "deployment": "app", "revision": "8", "images": "1.2.0 → 1.3.0", "causes": restartCause, "origin_line": "", "timeout": "10m0s"},
			want: "⏱️ <b>Rollout timed out</b> after 10m0s · <code>ns/app</code> (rev 8)\n🏷️ 1.2.0 → 1.3.0\n🔁 Restart",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertRender(t, cat, tt.key, tt.vars, tt.want)
		})
	}

	t.Run("watch.cause_scaled with {pod} rejected", func(t *testing.T) {
		assertOverrideErr(t, map[string]any{
			"watch": map[string]any{"cause_scaled": "\n📈 Scaled {from} → {to} {pod}"},
		}, "watch.cause_scaled", "{pod}")
	})
}

func TestSummaryTextsRender(t *testing.T) {
	cat := mustLoad(t, nil)
	completedPart := mustRender(t, cat, "watch.summary.completed_part", map[string]string{"completed": "4"})
	inProgressPart := mustRender(t, cat, "watch.summary.in_progress_part", map[string]string{"in_progress": "1"})
	failedPart := mustRender(t, cat, "watch.summary.failed_part", map[string]string{"failed": "1"})
	timedOutPart := mustRender(t, cat, "watch.summary.timed_out_part", map[string]string{"timed_out": "2"})
	changesPart := mustRender(t, cat, "watch.summary.changes_part", map[string]string{"changes": "v1.0.0 → v1.0.1"})
	durationPart := mustRender(t, cat, "watch.summary.duration_part", map[string]string{"duration": "4s"})

	tests := []struct {
		name string
		key  string
		vars map[string]string
		want string
	}{
		{
			name: "header with all four counts",
			key:  "watch.summary.header",
			vars: map[string]string{
				"total":            "8",
				"completed_part":   completedPart,
				"in_progress_part": inProgressPart,
				"failed_part":      failedPart,
				"timed_out_part":   timedOutPart,
			},
			want: "📦 Rollouts · 8 apps · ✅ 4 · 🔄 1 · ❌ 1 · ⏱️ 2\n",
		},
		{
			name: "header with zero counts omits their parts",
			key:  "watch.summary.header",
			vars: map[string]string{
				"total":            "4",
				"completed_part":   completedPart,
				"in_progress_part": "",
				"failed_part":      "",
				"timed_out_part":   "",
			},
			want: "📦 Rollouts · 4 apps · ✅ 4\n",
		},
		{
			name: "completed line with duration",
			key:  "watch.summary.completed",
			vars: map[string]string{
				"target":        "infrastructure/adguardhome",
				"changes_part":  changesPart,
				"duration_part": durationPart,
			},
			want: "✅ infrastructure/adguardhome  v1.0.0 → v1.0.1 · 4s",
		},
		{
			name: "completed line without duration",
			key:  "watch.summary.completed",
			vars: map[string]string{
				"target":        "infrastructure/adguardhome",
				"changes_part":  changesPart,
				"duration_part": "",
			},
			want: "✅ infrastructure/adguardhome  v1.0.0 → v1.0.1",
		},
		{
			name: "started line with empty changes shows no separator",
			key:  "watch.summary.started",
			vars: map[string]string{
				"target":       "infrastructure/github-runner",
				"changes_part": "",
			},
			want: "🔄 infrastructure/github-runner",
		},
		{
			name: "cause and separator fragments",
			key:  "watch.summary.cause_scaled",
			vars: map[string]string{"from": "1", "to": "2"},
			want: "📈 1 → 2",
		},
		{name: "cause restart icon", key: "watch.summary.cause_restart", want: "🔁"},
		{name: "cause template icon", key: "watch.summary.cause_template", want: "🧩"},
		{name: "icon separator", key: "watch.summary.icon_separator", want: " "},
		{name: "segment separator", key: "watch.summary.segment_separator", want: " · "},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertRender(t, cat, tt.key, tt.vars, tt.want)
		})
	}

	t.Run("header optional line placeholders accepted in override", func(t *testing.T) {
		overridden := mustLoad(t, map[string]any{
			"watch": map[string]any{
				"summary": map[string]any{
					"header":    "Rollouts ({total}){completed_part}{in_progress_part}{failed_part}{timed_out_part}\n",
					"completed": "OK {target}{changes_part}{duration_part}",
				},
			},
		})
		assertRender(t, overridden, "watch.summary.header", map[string]string{
			"total":            "2",
			"completed_part":   completedPart,
			"in_progress_part": "",
			"failed_part":      "",
			"timed_out_part":   "",
		}, "Rollouts (2) · ✅ 4\n")
		assertRender(t, overridden, "watch.summary.completed", map[string]string{
			"target":        "apps/dozzle",
			"changes_part":  "  v11.5.0 → v11.6.0",
			"duration_part": " · 3s",
		}, "OK apps/dozzle  v11.5.0 → v11.6.0 · 3s")
	})
}

func mustRender(t *testing.T, cat *Catalog, key string, vars map[string]string) string {
	t.Helper()
	got, err := cat.Render(key, vars)
	if err != nil {
		t.Fatalf("Render(%s) error = %v", key, err)
	}
	return got
}

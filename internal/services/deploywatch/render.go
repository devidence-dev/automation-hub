package deploywatch

import (
	"html"
	"strconv"
	"strings"

	"automation-hub/internal/services/kube"
)

// deploymentRevision returns the deployment.kubernetes.io/revision annotation when present,
// falling back to the Deployment's metadata.generation so revision is never empty.
func deploymentRevision(d kube.Deployment) string {
	if rev := strings.TrimSpace(d.Revision); rev != "" {
		return rev
	}
	return strconv.FormatInt(d.Generation, 10)
}

// imageTag extracts the tag from a container image reference, or returns the full reference
// when the image has no tag (such as digest-only or bare references).
func imageTag(ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	withoutDigest := ref
	if at := strings.IndexByte(ref, '@'); at >= 0 {
		withoutDigest = ref[:at]
	}
	lastSlash := strings.LastIndexByte(withoutDigest, '/')
	lastColon := strings.LastIndexByte(withoutDigest, ':')
	if lastColon > lastSlash {
		if tag := withoutDigest[lastColon+1:]; tag != "" {
			return tag
		}
	}
	return ref
}

// formatImages formats each non-empty container image as its tag (or full reference when untagged),
// joined with ", ".
func formatImages(images []string) string {
	tags := make([]string, 0, len(images))
	for _, img := range images {
		if tag := imageTag(img); tag != "" {
			tags = append(tags, tag)
		}
	}
	return strings.Join(tags, ", ")
}

// dropEmptyVars returns a copy of vars omitting any entry whose value is empty or whitespace-only,
// ensuring empty fields are never rendered into notifications.
func dropEmptyVars(vars map[string]string) map[string]string {
	out := make(map[string]string, len(vars))
	for k, v := range vars {
		if strings.TrimSpace(v) == "" {
			continue
		}
		out[k] = v
	}
	return out
}

// escapeVars returns a copy of vars with each value HTML-escaped for Telegram HTML parse mode.
func escapeVars(vars map[string]string) map[string]string {
	out := make(map[string]string, len(vars))
	for k, v := range vars {
		out[k] = html.EscapeString(v)
	}
	return out
}

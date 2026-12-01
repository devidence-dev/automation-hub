package deploywatch

import (
	"slices"
	"strconv"

	"automation-hub/internal/services/kube"
)

// changeCauses computes the image items and cause items for a Deployment rollout by
// comparing current against the rollout's baseline. It is pure and reads no clock or catalog.
func changeCauses(baseline *kube.Deployment, current kube.Deployment) ([]Item, []Item) {
	currContainers := containersOf(current)
	var baseContainers []kube.Container
	if baseline != nil {
		baseContainers = containersOf(*baseline)
	}
	images, imageChanged := imageItems(baseContainers, currContainers)
	if baseline == nil {
		return images, nil
	}
	reorderedOnly := containersReordered(baseContainers, currContainers)
	return images, rolloutCauses(*baseline, current, imageChanged, reorderedOnly)
}

// containersOf returns d.Containers when present, or falls back to d.Images with empty names
// so callers that only populate Images still match one-to-one in order.
func containersOf(d kube.Deployment) []kube.Container {
	if len(d.Containers) > 0 {
		return d.Containers
	}
	if len(d.Images) == 0 {
		return nil
	}
	containers := make([]kube.Container, len(d.Images))
	for i, img := range d.Images {
		containers[i] = kube.Container{Image: img}
	}
	return containers
}

// imageItems compares current containers to baseline containers matched by name (first match wins,
// one-to-one per name).
func imageItems(baseContainers, currContainers []kube.Container) ([]Item, bool) {
	baseQueues := buildBaselineQueues(baseContainers)
	items := make([]Item, 0, len(currContainers))
	changed := false
	for _, c := range currContainers {
		curTag := imageTag(c.Image)
		if curTag == "" {
			continue
		}
		if oldTag := popBaselineTag(baseQueues, c.Name); oldTag != "" && oldTag != curTag {
			items = append(items, Item{
				Key:  KeyWatchImageChange,
				Vars: map[string]string{"old": oldTag, "new": curTag},
			})
			changed = true
			continue
		}
		items = append(items, Item{
			Key:  KeyWatchImageTag,
			Vars: map[string]string{"tag": curTag},
		})
	}
	return items, changed
}

func buildBaselineQueues(containers []kube.Container) map[string][]string {
	if len(containers) == 0 {
		return nil
	}
	queues := make(map[string][]string, len(containers))
	for _, c := range containers {
		queues[c.Name] = append(queues[c.Name], c.Image)
	}
	return queues
}

func popBaselineTag(queues map[string][]string, name string) string {
	imgs := queues[name]
	if len(imgs) == 0 {
		return ""
	}
	img := imgs[0]
	queues[name] = imgs[1:]
	return imageTag(img)
}

// containersReordered reports whether base and curr contain the exact same containers (name and image)
// in a different order.
func containersReordered(base, curr []kube.Container) bool {
	if len(base) < 2 || len(base) != len(curr) || slices.Equal(base, curr) {
		return false
	}
	counts := make(map[kube.Container]int, len(base))
	for _, c := range base {
		counts[c]++
	}
	for _, c := range curr {
		counts[c]--
		if counts[c] < 0 {
			return false
		}
	}
	return true
}

func rolloutCauses(baseline, current kube.Deployment, imageChanged, reorderedOnly bool) []Item {
	var causes []Item
	if current.RestartedAt != "" && current.RestartedAt != baseline.RestartedAt {
		causes = append(causes, Item{Key: KeyWatchCauseRestart})
	}
	if current.Replicas != baseline.Replicas {
		causes = append(causes, Item{
			Key: KeyWatchCauseScaled,
			Vars: map[string]string{
				"from": strconv.FormatInt(int64(baseline.Replicas), 10),
				"to":   strconv.FormatInt(int64(current.Replicas), 10),
			},
		})
	}
	if !imageChanged && !reorderedOnly && len(causes) == 0 && current.Generation > baseline.Generation {
		causes = append(causes, Item{Key: KeyWatchCauseTemplate})
	}
	return causes
}

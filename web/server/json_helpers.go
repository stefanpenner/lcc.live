package server

import (
	"encoding/json"
	"sort"
	"strconv"
	"strings"

	"github.com/cespare/xxhash/v2"
	"github.com/stefanpenner/lcc-live/web/store"
)

// StableJSONHash generates a stable hash from a JSON-marshalable value.
// It ensures deterministic hashing by sorting slices before marshaling.
func StableJSONHash(v interface{}) (string, error) {
	// Marshal to JSON
	jsonData, err := json.Marshal(v)
	if err != nil {
		return "", err
	}

	// Generate hash
	hash := xxhash.Sum64(jsonData)
	return "\"" + strconv.FormatUint(hash, 10) + "\"", nil
}

// SortRoadConditions sorts road conditions by Id for stable ordering
func SortRoadConditions(conditions []store.RoadCondition) []store.RoadCondition {
	sorted := make([]store.RoadCondition, len(conditions))
	copy(sorted, conditions)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].Id < sorted[j].Id
	})
	return sorted
}

// SortEvents sorts events by ID and their Restrictions slices for stable ordering
func SortEvents(events []store.Event) []store.Event {
	sorted := make([]store.Event, len(events))
	copy(sorted, events)
	// Sort Restrictions slice within each event
	for i := range sorted {
		if len(sorted[i].Restrictions) > 0 {
			sort.Strings(sorted[i].Restrictions)
		}
	}
	// Sort events by ID
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].ID < sorted[j].ID
	})
	return sorted
}

type eventDedupeKey struct {
	road     string
	category string
	label    string
	closed   bool
}

func oppositeDirections(a, b string) bool {
	a = strings.ToUpper(strings.TrimSpace(a))
	b = strings.ToUpper(strings.TrimSpace(b))
	return (a == "EB" && b == "WB") || (a == "WB" && b == "EB") ||
		(a == "NB" && b == "SB") || (a == "SB" && b == "NB")
}

// FilterEvents collapses mirrored directional events (such as EB/WB full
// closures for the same segment) and exact-description duplicates.
func FilterEvents(events []store.Event) []store.Event {
	out := make([]store.Event, 0, len(events))
	byKey := make(map[eventDedupeKey][]int, len(events))

	for _, ev := range events {
		key := eventDedupeKey{
			road:     normalizeRouteToken(ev.RoadwayName),
			category: strings.ToLower(strings.TrimSpace(ev.EventCategory)),
			label:    strings.ToLower(eventLabel(ev)),
			closed:   ev.IsFullClosure,
		}

		merged := false
		for _, idx := range byKey[key] {
			cur := out[idx]
			sameDesc := strings.TrimSpace(cur.Description) != "" &&
				strings.EqualFold(strings.TrimSpace(cur.Description), strings.TrimSpace(ev.Description))
			mirrored := oppositeDirections(cur.DirectionOfTravel, ev.DirectionOfTravel)
			if !sameDesc && !mirrored {
				continue
			}
			latest := cur.LastUpdated
			if ev.LastUpdated > latest {
				latest = ev.LastUpdated
			}
			if ev.ID < cur.ID {
				cur = ev
			}
			cur.LastUpdated = latest
			out[idx] = cur
			merged = true
			break
		}
		if merged {
			continue
		}

		byKey[key] = append(byKey[key], len(out))
		out = append(out, ev)
	}
	return out
}

type roadDedupeKey struct {
	base        string
	road        string
	weather     string
	restriction string
}

type mergedRoadCondition struct {
	cond      store.RoadCondition
	base      string
	firstDir  string
	multiDirs bool
}

// stripDirectionSuffix splits a trailing UDOT direction tag ("(EB)", "(WB)",
// "(NB)", "(SB)") from a roadway name.
func stripDirectionSuffix(name string) (base, dir string) {
	trimmed := strings.TrimSpace(name)
	for _, suffix := range []string{"(EB)", "(WB)", "(NB)", "(SB)"} {
		if len(trimmed) > len(suffix) && strings.EqualFold(trimmed[len(trimmed)-len(suffix):], suffix) {
			prefix := trimmed[:len(trimmed)-len(suffix)]
			if strings.HasSuffix(prefix, " ") {
				return strings.TrimSpace(prefix), strings.ToUpper(suffix)
			}
		}
	}
	return trimmed, ""
}

func normalizeRestriction(r string) string {
	if !hasActiveRestriction(r) {
		return ""
	}
	return strings.TrimSpace(strings.ToLower(r))
}

// FilterRoadConditions filters out unwanted road conditions and collapses
// duplicate directional entries (e.g. EB/WB or NB/SB) that report identical
// road, weather, and restriction values for the same segment.
func FilterRoadConditions(conditions []store.RoadCondition) []store.RoadCondition {
	groups := make([]mergedRoadCondition, 0, len(conditions))
	index := make(map[roadDedupeKey]int, len(conditions))

	for _, cond := range conditions {
		base, dir := stripDirectionSuffix(cond.RoadwayName)
		// Filter out "SR-210 Mouth of Little Cottonwood to SR-190"
		if base == "SR-210 Mouth of Little Cottonwood to SR-190" {
			continue
		}

		key := roadDedupeKey{
			base:        strings.ToLower(base),
			road:        strings.TrimSpace(strings.ToLower(cond.RoadCondition)),
			weather:     strings.TrimSpace(strings.ToLower(cond.WeatherCondition)),
			restriction: normalizeRestriction(cond.Restriction),
		}

		if idx, exists := index[key]; exists {
			g := &groups[idx]
			if dir != g.firstDir {
				g.multiDirs = true
			}
			latest := g.cond.LastUpdated
			if cond.LastUpdated > latest {
				latest = cond.LastUpdated
			}
			if cond.Id < g.cond.Id {
				g.cond = cond
			}
			g.cond.LastUpdated = latest
			continue
		}

		index[key] = len(groups)
		groups = append(groups, mergedRoadCondition{
			cond:     cond,
			base:     base,
			firstDir: dir,
		})
	}

	filtered := make([]store.RoadCondition, len(groups))
	for i, g := range groups {
		cond := g.cond
		if g.multiDirs && g.base != "" {
			cond.RoadwayName = g.base
		}
		filtered[i] = cond
	}
	return filtered
}


package telemetry

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/stempeck/agentfactory/internal/fsutil"
)

// generationCache lets a rotation skip re-parsing closed generations unchanged since the last one.
// Unlike the retention record it is tolerant: one that will not read is an empty cache, because
// losing it costs a re-parse and never a count.
type generationCache struct {
	V     int                `json:"v"`
	Steps []cachedGeneration `json:"steps"`
	Cost  []cachedGeneration `json:"cost"`
}

// cachedGeneration is keyed on size, mtime and inode as well as the name, because appends take no
// lock, so a writer that opened the live file before a rotation can still grow the closed
// generation, and an older binary may rename a different file onto .1.
type cachedGeneration struct {
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	MtimeNS int64  `json:"mtime_ns"`
	Ino     uint64 `json:"ino"`
	Newest  string `json:"newest,omitempty"`
	HasTS   bool   `json:"has_ts"`
}

func readGenerationCache(telemetryDir, agent string) (steps, cost map[string]cachedGeneration) {
	raw, err := os.ReadFile(generationCachePath(telemetryDir, agent))
	if err != nil {
		return nil, nil
	}
	var c generationCache
	if json.Unmarshal(raw, &c) != nil || c.V != generationCacheVersion {
		return nil, nil
	}
	return cachedByName(c.Steps), cachedByName(c.Cost)
}

func cachedByName(entries []cachedGeneration) map[string]cachedGeneration {
	byName := make(map[string]cachedGeneration, len(entries))
	for _, e := range entries {
		byName[e.Name] = e
	}
	return byName
}

func (g *closedGeneration) recall(e cachedGeneration) bool {
	if e.Name != filepath.Base(g.path) || e.Size != g.size || e.MtimeNS != g.modTime.UnixNano() || e.Ino != g.ino {
		return false
	}
	var newest time.Time
	if e.HasTS {
		at, err := time.Parse(time.RFC3339Nano, e.Newest)
		if err != nil {
			return false
		}
		newest = at
	}
	g.newest, g.hasTS = newest, e.HasTS
	return true
}

func (g *closedGeneration) cacheEntry() cachedGeneration {
	e := cachedGeneration{
		Name:    filepath.Base(g.path),
		Size:    g.size,
		MtimeNS: g.modTime.UnixNano(),
		Ino:     g.ino,
		HasTS:   g.hasTS,
	}
	if g.hasTS {
		e.Newest = g.newest.UTC().Format(time.RFC3339Nano)
	}
	return e
}

// A failed write is not reported: it costs the next rotation a re-parse, never a deletion or a count.
func writeGenerationCache(telemetryDir, agent string, steps, cost []*closedGeneration) {
	c := generationCache{V: generationCacheVersion, Steps: survivorEntries(steps), Cost: survivorEntries(cost)}
	raw, err := json.Marshal(c)
	if err != nil {
		return
	}
	path := generationCachePath(telemetryDir, agent)
	if os.MkdirAll(filepath.Dir(path), 0o755) != nil {
		return
	}
	_ = fsutil.WriteFileAtomic(path, append(raw, '\n'), 0o644)
}

func survivorEntries(gens []*closedGeneration) []cachedGeneration {
	entries := make([]cachedGeneration, 0, len(gens))
	for _, g := range gens {
		if g.deletion == retained {
			entries = append(entries, g.cacheEntry())
		}
	}
	return entries
}

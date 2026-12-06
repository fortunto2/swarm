package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
)

// LimitsFile reads a status-line limits file ({"at", "limits": {"five_hour": {"used_percentage",
// "resets_at"}, ...}}), the shape Claude Code's status line and limits probes write. Remaining is
// what is left in the tightest window that has not reset yet. A missing, unreadable or day-old
// file is unknown: an unknown is not a reason to stop work.
func LimitsFile(path string, now time.Time) Quota {
	b, err := os.ReadFile(path)
	if err != nil {
		return Quota{Source: path + ": " + err.Error()}
	}
	var r struct {
		At     int64 `json:"at"`
		Limits map[string]struct {
			Used   *float64 `json:"used_percentage"`
			Resets int64    `json:"resets_at"`
		} `json:"limits"`
	}
	if json.Unmarshal(b, &r) != nil {
		return Quota{Source: path + ": not a limits file"}
	}
	if r.At > 0 && now.Unix()-r.At > 86400 {
		return Quota{Source: path + ": reading older than a day"}
	}
	q := Quota{Source: path, Remaining: 100}
	for _, win := range slices.Sorted(maps.Keys(r.Limits)) {
		w := r.Limits[win]
		if w.Used == nil || (w.Resets > 0 && w.Resets <= now.Unix()) {
			continue
		}
		if left := 100 - *w.Used; !q.Known || left < q.Remaining {
			q.Remaining, q.Resets = left, ""
			if w.Resets > 0 {
				q.Resets = time.Unix(w.Resets, 0).UTC().Format(time.RFC3339)
			}
		}
		q.Known = true
	}
	if !q.Known {
		q.Remaining = 0
		q.Source = path + ": no current window"
	}
	return q
}

// AgyUsage reads `agy usage`: one TSV line per model group, measured on agy 1.5.25 as
// "Gemini Models<TAB>Weekly Limit Remaining<TAB>99%<TAB>2026-12-13T21:37:57Z". The tightest
// line wins.
func AgyUsage(out string) Quota {
	q := Quota{Source: "agy usage", Remaining: 100}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(strings.TrimSpace(line), "\t")
		if len(f) < 3 || !strings.HasSuffix(f[2], "%") {
			continue
		}
		v, err := strconv.ParseFloat(strings.TrimSuffix(f[2], "%"), 64)
		if err != nil {
			continue
		}
		if !q.Known || v < q.Remaining {
			q.Remaining = v
			if len(f) > 3 {
				q.Resets = f[3]
			}
		}
		q.Known = true
	}
	if !q.Known {
		return Quota{Source: "agy usage: no quota line in " + strconv.Quote(firstLine(out))}
	}
	return q
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}

// Quotas reads every group's quota: its limits file, or its live probe. A probe gets 20
// seconds; a failure is an unknown with the reason in Source.
func (c *Catalog) Quotas(ctx context.Context, now time.Time) map[string]Quota {
	out := map[string]Quota{}
	for name, g := range c.Groups {
		switch {
		case g.Probe == "agy-usage":
			pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			b, err := exec.CommandContext(pctx, "agy", "usage").Output()
			cancel()
			if err != nil {
				out[name] = Quota{Source: fmt.Sprintf("agy usage: %v", err)}
				continue
			}
			out[name] = AgyUsage(string(b))
		case g.LimitsFile != "":
			out[name] = LimitsFile(expandHome(g.LimitsFile), now)
		default:
			out[name] = Quota{Source: "no limits_file or probe"}
		}
	}
	return out
}

func expandHome(p string) string {
	if strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return h + p[1:]
		}
	}
	return os.ExpandEnv(p)
}

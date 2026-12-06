// Package catalog is the model catalog as data (models.toml) and the router over it: given
// the weakest tier a request can live with and each quota group's remaining share, the
// cheapest model that will do.
package catalog

import (
	_ "embed"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

//go:embed models.toml
var Default []byte

type Group struct {
	Kind       string `toml:"kind" json:"kind"`
	Note       string `toml:"note" json:"note,omitempty"`
	LimitsFile string `toml:"limits_file" json:"limits_file,omitempty"`
	Probe      string `toml:"probe" json:"probe,omitempty"` // "agy-usage": read live
}

type Model struct {
	ID    string   `toml:"id" json:"id"`
	Model string   `toml:"model" json:"model"` // the CLI's --model; "" = its default
	Kind  string   `toml:"kind" json:"kind"`
	Tier  int      `toml:"tier" json:"tier"`
	Group string   `toml:"group" json:"group"`
	Rare  bool     `toml:"rare" json:"rare,omitempty"`
	Uses  []string `toml:"uses" json:"uses"`
	Note  string   `toml:"note" json:"note,omitempty"`
}

type Catalog struct {
	MinRemaining float64          `toml:"min_remaining" json:"min_remaining"`
	Groups       map[string]Group `toml:"groups" json:"groups"`
	Models       []Model          `toml:"models" json:"models"`
	Source       string           `toml:"-" json:"source"`
}

var (
	Kinds = []string{"claude", "codex", "antigravity"}
	Uses  = []string{"lead", "code", "review", "research", "second-opinion", "hard"}
)

// Parse reads and validates one catalog; every problem is reported at once.
func Parse(b []byte, source string) (*Catalog, error) {
	var c Catalog
	md, err := toml.Decode(string(b), &c)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", source, err)
	}
	c.Source = source
	var errs []error
	bad := func(f string, a ...any) { errs = append(errs, fmt.Errorf(source+": "+f, a...)) }
	for _, k := range md.Undecoded() {
		bad("unknown key %s", k)
	}
	if c.MinRemaining < 0 || c.MinRemaining >= 100 {
		bad("min_remaining = %v, want 0..99", c.MinRemaining)
	}
	for _, name := range slices.Sorted(maps.Keys(c.Groups)) {
		g := c.Groups[name]
		if !slices.Contains(Kinds, g.Kind) {
			bad("groups.%s.kind = %q, want one of %v", name, g.Kind, Kinds)
		}
		if g.Probe != "" && g.Probe != "agy-usage" {
			bad("groups.%s.probe = %q, want agy-usage or nothing", name, g.Probe)
		}
	}
	seen := map[string]bool{}
	for i, m := range c.Models {
		at := fmt.Sprintf("models[%d] (%s)", i, m.ID)
		if m.ID == "" || seen[m.ID] {
			bad("%s: id empty or repeated", at)
		}
		seen[m.ID] = true
		if m.Tier < 1 || m.Tier > 4 {
			bad("%s: tier %d, want 1 (strongest) .. 4 (cheapest)", at, m.Tier)
		}
		g, ok := c.Groups[m.Group]
		switch {
		case !ok:
			bad("%s: group %q is not declared", at, m.Group)
		case g.Kind != m.Kind:
			bad("%s: kind %q draws from group %s of kind %q", at, m.Kind, m.Group, g.Kind)
		}
		for _, u := range m.Uses {
			if !slices.Contains(Uses, u) {
				bad("%s: use %q, want one of %v", at, u, Uses)
			}
		}
	}
	if len(c.Models) == 0 {
		bad("no models")
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return &c, nil
}

// Load: the first of path, $SWARM_MODELS, <profileDir>/models.toml that exists, else the
// built-in catalog. A named file that cannot be read is an error, never a silent default.
func Load(path, profileDir string) (*Catalog, error) {
	if path == "" {
		path = os.Getenv("SWARM_MODELS")
	}
	if path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		return Parse(b, path)
	}
	if profileDir != "" {
		p := profileDir + "/models.toml"
		if b, err := os.ReadFile(p); err == nil {
			return Parse(b, p)
		}
	}
	return Parse(Default, "built-in")
}

// Find: a model by catalog id or by its CLI model name.
func (c *Catalog) Find(name string) (Model, bool) {
	for _, m := range c.Models {
		if m.ID == name || (m.Model != "" && m.Model == name) {
			return m, true
		}
	}
	return Model{}, false
}

// Request: what a caller needs. Tier is the weakest tier that will do (0 = any, i.e. 4).
type Request struct {
	Tier    int
	Use     string // "" = any
	Kind    string // "" = any provider
	NotKind string // a second opinion comes from another family than the asker's
	Model   string // named outright: tier and use are not consulted, quota still is
}

// Quota: one group's reading. Known=false means nobody could tell; that is not a stop.
type Quota struct {
	Known     bool
	Remaining float64 // percent left in the tightest window
	Resets    string  // RFC 3339, when it comes back
	Source    string
}

// Choice: the model picked and why, plus what was passed over and why, for the log.
type Choice struct {
	Model   Model    `json:"model"`
	Reason  string   `json:"reason"`
	Skipped []string `json:"skipped,omitempty"`
}

// Pick: the cheapest model that satisfies the request. Candidates are those at tier <= the
// request's (stronger or equal), with the use and kind asked for; they are tried weakest
// tier first, catalog order within a tier, rare ones after the rest of their tier and never
// below tier 1. A group under min_remaining is skipped; an unknown group is not.
func (c *Catalog) Pick(req Request, quotas map[string]Quota) (Choice, error) {
	low := func(m Model) (string, bool) {
		q := quotas[m.Group]
		if q.Known && q.Remaining < c.MinRemaining {
			s := fmt.Sprintf("%s: group %s at %.0f%% left (< %.0f%%)", m.ID, m.Group, q.Remaining, c.MinRemaining)
			if q.Resets != "" {
				s += ", back " + q.Resets
			}
			return s, true
		}
		return "", false
	}
	quotaNote := func(m Model) string {
		if q := quotas[m.Group]; q.Known {
			return fmt.Sprintf("group %s %.0f%% left", m.Group, q.Remaining)
		}
		return "group " + m.Group + " quota unknown"
	}
	if req.Model != "" {
		m, ok := c.Find(req.Model)
		if !ok {
			return Choice{}, fmt.Errorf("model %q is not in the catalog (%s)", req.Model, c.Source)
		}
		if why, out := low(m); out {
			return Choice{}, errors.New("named model is out of quota: " + why)
		}
		return Choice{Model: m, Reason: fmt.Sprintf("%s named outright (tier %d, %s)", m.ID, m.Tier, quotaNote(m))}, nil
	}
	need := req.Tier
	if need == 0 {
		need = 4
	}
	var cands []Model
	for _, m := range c.Models {
		if m.Tier > need || (req.Use != "" && !slices.Contains(m.Uses, req.Use)) ||
			(req.Kind != "" && m.Kind != req.Kind) || (req.NotKind != "" && m.Kind == req.NotKind) {
			continue
		}
		if m.Rare && need != 1 {
			continue // rare models answer only an explicit tier-1 request
		}
		cands = append(cands, m)
	}
	slices.SortStableFunc(cands, func(a, b Model) int {
		if a.Tier != b.Tier {
			return b.Tier - a.Tier // weakest (cheapest) first
		}
		switch {
		case a.Rare && !b.Rare:
			return 1
		case b.Rare && !a.Rare:
			return -1
		}
		return 0
	})
	var skipped []string
	for _, m := range cands {
		if why, out := low(m); out {
			skipped = append(skipped, why)
			continue
		}
		reason := fmt.Sprintf("%s: cheapest tier (%d) meeting tier<=%d", m.ID, m.Tier, need)
		if req.Use != "" {
			reason += " for " + req.Use
		}
		return Choice{Model: m, Reason: reason + ", " + quotaNote(m), Skipped: skipped}, nil
	}
	filters := []string{fmt.Sprintf("tier<=%d", need)}
	for k, v := range map[string]string{"use": req.Use, "kind": req.Kind, "not kind": req.NotKind} {
		if v != "" {
			filters = append(filters, k+" "+v)
		}
	}
	slices.Sort(filters[1:])
	msg := "no model fits " + strings.Join(filters, ", ")
	if len(skipped) > 0 {
		msg += "; out of quota: " + strings.Join(skipped, "; ")
	}
	return Choice{Skipped: skipped}, errors.New(msg)
}

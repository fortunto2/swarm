package catalog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func builtIn(t *testing.T) *Catalog {
	t.Helper()
	c, err := Parse(Default, "built-in")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestBuiltInCatalogSeed(t *testing.T) {
	c := builtIn(t)
	for id, tier := range map[string]int{"fable": 1, "opus": 2, "sonnet": 3, "haiku": 4, "gemini": 4, "codex": 2} {
		m, ok := c.Find(id)
		if !ok || m.Tier != tier {
			t.Errorf("%s: %+v, want tier %d", id, m, tier)
		}
	}
	if f, _ := c.Find("claude-fable-5-2"); !f.Rare || f.Group != "fable" {
		t.Errorf("fable must be rare and on its own quota group: %+v", f)
	}
	if c.MinRemaining != 15 {
		t.Errorf("min_remaining %v, want 15", c.MinRemaining)
	}
}

func TestParseReportsEveryProblem(t *testing.T) {
	_, err := Parse([]byte(`
min_remaining = 120
[groups.g]
kind = "gemini"
[[models]]
id = "a"
kind = "claude"
tier = 9
group = "nope"
uses = ["vibes"]
colour = "red"
`), "t")
	if err == nil {
		t.Fatal("want errors")
	}
	for _, want := range []string{"min_remaining", "groups.g.kind", "tier 9", `group "nope"`, `use "vibes"`, "unknown key"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %q:\n%v", want, err)
		}
	}
}

func TestPickCheapestThatWillDo(t *testing.T) {
	c := builtIn(t)
	all := map[string]Quota{} // every group unknown: unknown is not a stop
	pick := func(req Request, q map[string]Quota) string {
		t.Helper()
		ch, err := c.Pick(req, q)
		if err != nil {
			return "error: " + err.Error()
		}
		return ch.Model.ID
	}
	cases := []struct {
		req  Request
		q    map[string]Quota
		want string
	}{
		{Request{Tier: 4}, all, "gemini"},
		{Request{Tier: 4, Use: "review"}, all, "haiku"},              // gemini is out of review since 14.12
		{Request{Tier: 3, Use: "code"}, all, "sonnet"},               // cheapest tier 3
		{Request{Tier: 1}, all, "astra"},                             // Astra first since 14.12, Fable is rare
		{Request{Tier: 2, Kind: "claude", Use: "hard"}, all, "opus"}, // nothing at tier 2 is for hard: a stronger one serves
		{Request{Tier: 4, Use: "review"}, map[string]Quota{"antigravity": {Known: true, Remaining: 10}}, "haiku"},
		{Request{Tier: 1}, map[string]Quota{"codex": {Known: true, Remaining: 5}}, "fable"}, // astra out: the rare one steps in
		{Request{Tier: 2, Use: "hard"}, map[string]Quota{"claude": {Known: true, Remaining: 5}}, "astra"},
		{Request{Tier: 2, Use: "hard"}, map[string]Quota{"claude": {Known: true, Remaining: 5}, "codex": {Known: true, Remaining: 5}}, "error: "}, // never fable below tier 1
		{Request{Tier: 4, Use: "second-opinion", NotKind: "claude"}, all, "codex"},
		{Request{Model: "fable"}, all, "fable"},
		{Request{Model: "claude-sonnet-5-6"}, all, "sonnet"},
		{Request{Model: "gemini"}, map[string]Quota{"antigravity": {Known: true, Remaining: 3}}, "error: "},
		{Request{Tier: 4, Kind: "antigravity"}, map[string]Quota{"antigravity": {Known: true, Remaining: 15}}, "gemini"}, // 15 is not under 15
	}
	for i, tc := range cases {
		got := pick(tc.req, tc.q)
		if (strings.HasSuffix(tc.want, ": ") && !strings.HasPrefix(got, tc.want)) || (!strings.HasSuffix(tc.want, ": ") && got != tc.want) {
			t.Errorf("case %d %+v: got %q, want %q", i, tc.req, got, tc.want)
		}
	}
	ch, _ := c.Pick(Request{Tier: 1}, map[string]Quota{"codex": {Known: true, Remaining: 10, Resets: "2026-12-13T21:37:57Z"}})
	if len(ch.Skipped) != 1 || !strings.Contains(ch.Skipped[0], "10% left") || !strings.Contains(ch.Skipped[0], "2026-12-13") ||
		!strings.Contains(ch.Reason, "quota unknown") {
		t.Errorf("the log must say what was skipped and why: %+v", ch)
	}
}

func TestQuotaReaders(t *testing.T) {
	q := AgyUsage("Gemini Models\tWeekly Limit Remaining\t99%\t2026-12-13T21:37:57Z\n")
	if !q.Known || q.Remaining != 99 || q.Resets != "2026-12-13T21:37:57Z" {
		t.Fatalf("agy usage: %+v", q)
	}
	if q := AgyUsage("A\tWeekly\t40%\tx\nB\tDaily\t12%\ty\n"); q.Remaining != 12 || q.Resets != "y" {
		t.Fatalf("tightest line: %+v", q)
	}
	if q := AgyUsage("Error: not logged in"); q.Known {
		t.Fatalf("garbage read as a quota: %+v", q)
	}

	now := time.Unix(1_800_000_000, 0)
	f := filepath.Join(t.TempDir(), "l.json")
	write := func(s string) { _ = os.WriteFile(f, []byte(s), 0o600) }
	write(`{"at":1800000000,"limits":{"five_hour":{"used_percentage":30,"resets_at":1800003600},"seven_day":{"used_percentage":91,"resets_at":1800300000}}}`)
	if q := LimitsFile(f, now); !q.Known || q.Remaining != 9 || !strings.HasPrefix(q.Resets, "2027-01-") {
		t.Fatalf("tightest window: %+v", q)
	}
	write(`{"at":1800000000,"limits":{"seven_day":{"used_percentage":99,"resets_at":1799999000}}}`)
	if q := LimitsFile(f, now); q.Known {
		t.Fatalf("a window already reset counts: %+v", q)
	}
	write(`{"at":1799000000,"limits":{"seven_day":{"used_percentage":99,"resets_at":1800300000}}}`)
	if q := LimitsFile(f, now); q.Known {
		t.Fatalf("a day-old reading counts: %+v", q)
	}
	if q := LimitsFile(f+".missing", now); q.Known {
		t.Fatalf("a missing file counts: %+v", q)
	}
}

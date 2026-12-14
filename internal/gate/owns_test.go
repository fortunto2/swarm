package gate

import "testing"

func TestOwnsGlobs(t *testing.T) {
	cases := []struct {
		claim, file string
		want        bool
	}{
		{"src/app/api/tools/**", "src/app/api/tools/[slug]/route.ts", true},
		{"src/app/api/tools/**", "src/app/api/tools/a/b/c.ts", true},
		{"src/app/api/tools/**", "src/app/api/other/x.ts", false},
		{"src/**/route.ts", "src/app/api/route.ts", true},
		{"src/**/route.ts", "src/route.ts", true},
		{"src/**/route.ts", "src/app/page.ts", false},
		{"src/app/[slug]/page.tsx", "src/app/[slug]/page.tsx", true},
		{"src/app/[slug]/*.tsx", "src/app/[slug]/page.tsx", true},
		{"src/app/[slug]/page.tsx", "src/app/s/page.tsx", false},
		{"src/*.go", "src/a.go", true},
		{"src/*.go", "src/sub/a.go", false},
		{"a?.go", "ab.go", true},
		{"**", "any/thing", true},
		{"dir/", "dir/x/y", true},
		{"exact.txt", "exact.txt", true},
	}
	for _, c := range cases {
		if got := owns(c.claim, c.file); got != c.want {
			t.Errorf("owns(%q, %q) = %v, want %v", c.claim, c.file, got, c.want)
		}
	}
}

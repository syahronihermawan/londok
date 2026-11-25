package app

import (
	"slices"
	"strings"
	"testing"
)

func TestSplitCommand(t *testing.T) {
	for line, want := range map[string][]string{
		"pnpm dev --port 5007":          {"pnpm", "dev", "--port", "5007"},
		"  go   test  ./... ":           {"go", "test", "./..."},
		`echo "halo dunia"`:             {"echo", "halo dunia"},
		`echo 'a "b"' c\ d`:             {"echo", `a "b"`, "c d"},
		`bash -c "pnpm build && x \$y"`: {"bash", "-c", "pnpm build && x $y"},
		`printf "a\nb"`:                 {"printf", `a\nb`},
		`x "" ''`:                       {"x", "", ""},
		`a"b c"d`:                       {"ab cd"},
	} {
		got, err := SplitCommand(line)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("SplitCommand(%q) = %q, %v; want %q", line, got, err, want)
		}
		if back, err := SplitCommand(JoinCommand(want)); err != nil || !slices.Equal(back, want) {
			t.Errorf("round trip of %q: %q, %v", want, back, err)
		}
	}
	for line, want := range map[string]string{
		"":          "empty",
		"   ":       "empty",
		`echo "abc`: "unclosed quote",
		`echo \`:    "ends with a backslash",
		"a\nb":      "single line",
	} {
		if _, err := SplitCommand(line); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("SplitCommand(%q) error = %v, want %q", line, err, want)
		}
	}
}

func TestShellHint(t *testing.T) {
	hint := ShellHint("pnpm build && pnpm preview > out.log")
	for _, want := range []string{"&& (run the next command)", "> (redirect)", "passed to pnpm as text", "bash -c 'pnpm build && pnpm preview > out.log'"} {
		if !strings.Contains(hint, want) {
			t.Errorf("hint missing %q: %s", want, hint)
		}
	}
	if h := ShellHint(`bash -c "a && b"`); h != "" {
		t.Errorf("explicit shell: %q", h)
	}
	if h := ShellHint("pnpm dev"); h != "" {
		t.Errorf("plain command: %q", h)
	}
	if f := ShellFeatures([]string{"a", "x||y"}); !slices.Equal(f, []string{"|| (run on failure)"}) {
		t.Errorf("|| = %v", f)
	}
}

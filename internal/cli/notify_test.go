package cli

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestDesktopNotifier(t *testing.T) {
	var got []string
	n := desktopNotifier{goos: "linux", lookPath: func(name string) (string, error) { return "/usr/bin/" + name, nil },
		run: func(_ context.Context, name string, args ...string) error {
			got = append([]string{name}, args...)
			return nil
		}}
	title := `claude "is" waiting`
	body := "app/dev: $(rm -rf ~); `x`"
	if err := n.Notify(context.Background(), title, body); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, "|") != "/usr/bin/notify-send|--app-name=DevDock|--|"+title+"|"+body {
		t.Errorf("linux = %q", got)
	}
	n.goos = "darwin"
	n.Notify(context.Background(), title, body)
	if got[0] != "/usr/bin/osascript" || got[len(got)-2] != title || got[len(got)-1] != body || strings.Contains(strings.Join(got[1:len(got)-2], " "), "rm -rf") {
		t.Errorf("darwin = %q", got)
	}
	n.goos = "plan9"
	if err := n.Notify(context.Background(), "a", "b"); err == nil {
		t.Error("unsupported platform accepted")
	}
	n.goos = "linux"
	n.lookPath = func(string) (string, error) { return "", errors.New("missing") }
	if err := n.Notify(context.Background(), "a", "b"); err == nil || !strings.Contains(err.Error(), "notify-send is not installed") {
		t.Errorf("missing tool: %v", err)
	}
}

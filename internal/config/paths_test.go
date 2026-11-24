package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocate(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		flag    string
		env     map[string]string
		home    func() (string, error)
		want    string
		wantErr string
	}{
		{
			name: "flag wins over everything",
			flag: "/etc/devdock.yaml",
			env:  map[string]string{EnvConfigPath: "/env.yaml", "XDG_CONFIG_HOME": "/xdg"},
			want: "/etc/devdock.yaml",
		},
		{
			name: "relative flag resolves against cwd",
			flag: "conf/dd.yaml",
			want: filepath.Join(cwd, "conf/dd.yaml"),
		},
		{
			name: "flag expands home",
			flag: "~/dd.yaml",
			want: "/home/test/dd.yaml",
		},
		{
			name: "env var over XDG",
			env:  map[string]string{EnvConfigPath: "~/env.yaml", "XDG_CONFIG_HOME": "/xdg"},
			want: "/home/test/env.yaml",
		},
		{
			name: "XDG config home",
			env:  map[string]string{"XDG_CONFIG_HOME": "/xdg"},
			want: "/xdg/devdock/config.yaml",
		},
		{
			name: "relative XDG ignored",
			env:  map[string]string{"XDG_CONFIG_HOME": "xdg"},
			want: "/home/test/.config/devdock/config.yaml",
		},
		{
			name: "default",
			want: "/home/test/.config/devdock/config.yaml",
		},
		{
			name:    "no home",
			home:    noHome,
			wantErr: "use --config or DEVDOCK_CONFIG",
		},
		{
			name:    "relative home",
			home:    func() (string, error) { return "home", nil },
			wantErr: "not absolute",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			getenv := func(k string) string { return tt.env[k] }
			home := tt.home
			if home == nil {
				home = fakeHome
			}
			got, err := Locate(tt.flag, getenv, home)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Locate error = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("Locate = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestExpandHome(t *testing.T) {
	tests := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"~", "/home/test", false},
		{"~/", "/home/test", false},
		{"~/a/b", "/home/test/a/b", false},
		{"/abs", "/abs", false},
		{"rel/~", "rel/~", false},
		{"~bob", "", true},
		{"~bob/x", "", true},
	}
	for _, tt := range tests {
		got, err := expandHome(tt.in, fakeHome)
		if (err != nil) != tt.wantErr || got != tt.want {
			t.Errorf("expandHome(%q) = %q, %v; want %q, err=%v", tt.in, got, err, tt.want, tt.wantErr)
		}
	}
}

func TestStateDir(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		home    func() (string, error)
		want    string
		wantErr bool
	}{
		{name: "XDG state home", env: map[string]string{"XDG_STATE_HOME": "/xdg/state"}, want: "/xdg/state/devdock"},
		{name: "relative XDG ignored", env: map[string]string{"XDG_STATE_HOME": "state"}, want: "/home/test/.local/state/devdock"},
		{name: "default", want: "/home/test/.local/state/devdock"},
		{name: "no home", home: noHome, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := tt.home
			if home == nil {
				home = fakeHome
			}
			got, err := StateDir(func(k string) string { return tt.env[k] }, home)
			if (err != nil) != tt.wantErr || got != tt.want {
				t.Fatalf("StateDir = %q, %v; want %q, err=%v", got, err, tt.want, tt.wantErr)
			}
		})
	}
}

func TestDataDir(t *testing.T) {
	env := map[string]string{"XDG_DATA_HOME": "/xdg/data"}
	if got, _ := DataDir(func(k string) string { return env[k] }, fakeHome); got != "/xdg/data/devdock" {
		t.Errorf("XDG: %s", got)
	}
	if got, _ := DataDir(func(string) string { return "" }, fakeHome); got != "/home/test/.local/share/devdock" {
		t.Errorf("default: %s", got)
	}
	if _, err := DataDir(func(string) string { return "" }, noHome); err == nil {
		t.Error("no home accepted")
	}
}

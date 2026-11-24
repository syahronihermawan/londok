package domain

import (
	"strings"
	"testing"
)

func TestValidateName(t *testing.T) {
	tests := []struct {
		name  string
		input string
		valid bool
	}{
		{"simple", "api", true},
		{"digits first", "1st-app", true},
		{"dots underscores dashes", "my_app.v2-dev", true},
		{"single char", "a", true},
		{"max length", "a" + strings.Repeat("b", 62), true},
		{"empty", "", false},
		{"too long", "a" + strings.Repeat("b", 63), false},
		{"uppercase", "Api", false},
		{"leading dash", "-api", false},
		{"leading dot", ".api", false},
		{"dot dot", "..", false},
		{"slash", "a/b", false},
		{"space", "my app", false},
		{"unicode", "café", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateName(tt.input)
			if tt.valid && err != nil {
				t.Fatalf("ValidateName(%q) = %v, want nil", tt.input, err)
			}
			if !tt.valid && err == nil {
				t.Fatalf("ValidateName(%q) = nil, want error", tt.input)
			}
		})
	}
}

func TestParseMode(t *testing.T) {
	tests := []struct {
		input   string
		want    Mode
		wantErr string
	}{
		{"managed", ModeManaged, ""},
		{"interactive", ModeInteractive, ""},
		{"", "", "mode is required"},
		{"pty", "", `unsupported mode "pty"`},
		{"Managed", "", `unsupported mode "Managed"`},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got, err := ParseMode(tt.input)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("ParseMode(%q) error = %v, want containing %q", tt.input, err, tt.wantErr)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("ParseMode(%q) = %q, %v; want %q, nil", tt.input, got, err, tt.want)
			}
		})
	}
}

func TestProjectWorkspace(t *testing.T) {
	p := Project{Name: "app", Workspaces: []Workspace{{Name: "dev"}, {Name: "test"}}}
	if w, ok := p.Workspace("test"); !ok || w.Name != "test" {
		t.Fatalf("Workspace(test) = %+v, %v", w, ok)
	}
	if _, ok := p.Workspace("missing"); ok {
		t.Fatal("Workspace(missing) found, want not found")
	}
}

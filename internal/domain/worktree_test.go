package domain

import (
	"strings"
	"testing"
)

func TestSlug(t *testing.T) {
	tests := map[string]string{
		"Tambah validasi email":         "tambah-validasi-email",
		"  Fix: README typo!!  ":        "fix-readme-typo",
		"Café & résumé":                 "caf-r-sum",
		"../../etc/passwd":              "etc-passwd",
		"":                              "task",
		"日本語":                           "task",
		"a--b__c":                       "a-b-c",
		strings.Repeat("abcdefghij", 6): "abcdefghijabcdefghijabcdefghijabcdefghij",
		"word " + strings.Repeat("x", 34) + " tail": "word-" + strings.Repeat("x", 34),
	}
	for in, want := range tests {
		got := Slug(in)
		if got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
		if len(got) > maxSlug || strings.HasPrefix(got, "-") || strings.HasSuffix(got, "-") {
			t.Errorf("Slug(%q) = %q is malformed", in, got)
		}
	}
}

func TestWorktreeNames(t *testing.T) {
	if got := WorktreeBranch(12, "Add login"); got != "devdock/T12-add-login" {
		t.Errorf("branch = %q", got)
	}
	if got := WorktreeName(3, "!!"); got != "T3-task" {
		t.Errorf("name = %q", got)
	}
}

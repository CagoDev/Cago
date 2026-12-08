package main

import (
	"slices"
	"testing"
)

func TestLanguagePreferences(t *testing.T) {
	ui := func() []string { return []string{"zh-CN", "en-US"} }
	for _, tc := range []struct {
		vars map[string]string
		want []string
	}{
		{map[string]string{}, []string{"zh-CN", "en-US"}},
		{map[string]string{"CAGO_LANG": "ja"}, []string{"ja", "zh-CN", "en-US"}},
		{map[string]string{"CAGO_LANG": ""}, []string{"zh-CN", "en-US"}},
		// LANG is often set by Unix-like shells on Windows and does not
		// reflect the user's choice of display language.
		{map[string]string{"LANG": "en_US.UTF-8"}, []string{"zh-CN", "en-US"}},
	} {
		if got := languagePreferences(env(tc.vars), ui); !slices.Equal(got, tc.want) {
			t.Errorf("languagePreferences(%v) = %q, want %q", tc.vars, got, tc.want)
		}
	}
}

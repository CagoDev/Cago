package main

// langEnv names the environment variable that chooses the language of
// Cago's messages, such as "zh-CN". It overrides the display language of
// the system.
const langEnv = "CAGO_LANG"

// languagePreferences returns the languages in which the user wants to read
// Cago's messages, most preferred first: the value of CAGO_LANG, if set,
// then the display languages that uiLanguages reports.
func languagePreferences(lookup func(string) (string, bool), uiLanguages func() []string) []string {
	var prefs []string
	if v, _ := lookup(langEnv); v != "" {
		prefs = append(prefs, v)
	}
	return append(prefs, uiLanguages()...)
}

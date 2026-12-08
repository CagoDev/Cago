package platform

import "golang.org/x/sys/windows"

// UILanguages returns the user's preferred display languages, most
// preferred first, as BCP 47 language tags such as "zh-CN". It returns nil
// if Windows cannot tell them.
func UILanguages() []string {
	langs, err := windows.GetUserPreferredUILanguages(windows.MUI_LANGUAGE_NAME)
	if err != nil {
		return nil
	}
	return langs
}

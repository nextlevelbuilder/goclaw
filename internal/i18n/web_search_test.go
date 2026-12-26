package i18n

import "testing"

func TestWebSearchCatalogs(t *testing.T) {
	for _, locale := range []string{LocaleEN, LocaleVI, LocaleZH, LocaleKO, LocaleRU} {
		for _, key := range []string{
			MsgContextDevInvalidRequest, MsgContextDevUnsupportedFilters,
			MsgContextDevRequestFailed, MsgContextDevHTTPStatus,
			MsgContextDevUnreadableResponse, MsgContextDevInvalidResponse,
			MsgWebSearchFailed, MsgWebSearchNotConfigured,
		} {
			if catalogs[locale][key] == "" {
				t.Errorf("missing %s translation for %s", locale, key)
			}
		}
	}
}

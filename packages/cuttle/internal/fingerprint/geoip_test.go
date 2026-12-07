package fingerprint

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

const testExitIP = "203.0.113.7"

var errNoRoute = errors.New("no route")

func TestResolveProxyGeoNilExitIP(t *testing.T) {
	// The default-seed direct-egress path and the test harness both use a zero
	// GeoResolver (nil ExitIP); it must degrade to empty, not panic.
	tz, locale := GeoResolver{}.ResolveProxyGeo("")
	if tz != "" || locale != "" {
		t.Errorf("got (%q,%q), want both empty", tz, locale)
	}
}

func TestResolveProxyGeoDegrades(t *testing.T) {
	echoFails := func(string) (string, error) { return "", errNoRoute }
	echoOK := func(string) (string, error) { return testExitIP, nil }
	tests := []struct {
		name        string
		exitIP      ExitIPFunc
		dbPath      string
		resolveHost func(string) string
		wantDB      bool // an IP reached the geo DB lookup
	}{
		{
			name:        "echo and host resolution both fail yields nothing",
			exitIP:      echoFails,
			resolveHost: func(string) string { return "" },
		},
		{
			name:        "echo failure falls back to proxy host resolution",
			exitIP:      echoFails,
			resolveHost: func(string) string { return testExitIP },
			wantDB:      true,
		},
		{
			name:   "no db degrades to empty",
			exitIP: echoOK,
			wantDB: true,
		},
		{
			name:   "missing db file degrades to empty",
			exitIP: echoOK,
			dbPath: "testdata/does-not-exist.mmdb",
			wantDB: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dbLookedUp := false
			r := GeoResolver{
				ExitIP:      tt.exitIP,
				DBPath:      func() string { dbLookedUp = true; return tt.dbPath },
				ResolveHost: tt.resolveHost,
			}
			tz, locale := r.ResolveProxyGeo("http://proxy.example:8080")
			if tz != "" || locale != "" {
				t.Errorf("got (%q,%q), want both empty", tz, locale)
			}
			if dbLookedUp != tt.wantDB {
				t.Errorf("geo DB looked up=%v, want %v", dbLookedUp, tt.wantDB)
			}
		})
	}
}

func TestEnglishContentLocale(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ in, want string }{
		{"pt-PT", "en-GB"}, // Europe, no Chrome en-PT
		{"de-DE", "en-GB"},
		{"en-MT", "en-GB"},
		{"ja-JP", "en-US"},
		{"pt-BR", "en-US"},
		{"en-SG", "en-US"},
		{"hi-IN", "en-IN"}, // Chrome offers en-IN
		{"en-GB", "en-GB"},
		{"en-US", "en-US"},
		{"", ""},       // no geo resolved
		{"de", "de"},   // no region - leave it alone
		{"-PT", "-PT"}, // malformed
	} {
		if got := EnglishContentLocale(tc.in); got != tc.want {
			t.Errorf("EnglishContentLocale(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// Every locale the country map can produce must come out as an English
// variant Chrome's own language list offers.
func TestEnglishContentLocaleCoversCountryMap(t *testing.T) {
	t.Parallel()
	for country, locale := range CountryLocaleMap {
		got := EnglishContentLocale(locale)
		region, ok := strings.CutPrefix(got, "en-")
		if !ok || !slices.Contains(chromeEnglishRegions, region) {
			t.Errorf("%s (%s): got %q, want an English variant Chrome offers", country, locale, got)
		}
	}
}

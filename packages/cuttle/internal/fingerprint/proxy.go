package fingerprint

import (
	"slices"
	"strconv"
	"strings"
)

// EnsureProxyScheme prepends http:// to a schemeless proxy URL so parsers can
// extract the hostname.
func EnsureProxyScheme(proxyURL string) string {
	if strings.Contains(proxyURL, "://") {
		return proxyURL
	}
	return "http://" + proxyURL
}

// NormalizeSocksStringURL re-encodes credentials in a proxy URL so Chromium's
// parser does not truncate them at special characters. It is idempotent on
// already-encoded input and passes unparseable input through unchanged.
func NormalizeSocksStringURL(rawurl string) string {
	u := urlparse(rawurl)
	if _, _, err := u.port(); err != nil {
		return rawurl
	}
	user, userSet, pass, passSet := u.userinfo()
	if !userSet && !passSet {
		return rawurl
	}
	rawUser := ""
	if userSet {
		rawUser = user
	}
	encUser := ""
	if rawUser != "" {
		encUser = pyQuote(pyUnquote(rawUser))
	}
	encPass := ""
	passPresent := false
	if passSet {
		passPresent = true
		if pass != "" {
			encPass = pyQuote(pyUnquote(pass))
		}
	}
	port, hasPort, _ := u.port()
	return assembleProxyURL(u.scheme, u.hostname(), hasPort, port, encUser, encPass, passPresent, u.path, u.params, u.query, u.fragment)
}

// SplitProxyAuth strips inline credentials from an http(s) proxy URL. Stock
// Chromium and the free forks reject credentials on --proxy-server, so the
// cred-less URL is used there and the username/password are answered over CDP
// (Fetch.continueWithAuth). SOCKS and cred-less proxies pass through unchanged
// with empty credentials.
//
// It byte-matches CPython's urlsplit + SplitResult.username/password (raw,
// percent-encoding preserved) / hostname (lowercased) / port (re-rendered) +
// urlunsplit, so both the argv and the credentials answered to the proxy are
// identical to what CPython's urllib.parse produces.
func SplitProxyAuth(proxy string) (string, string, string) {
	u := urlsplit(proxy)
	rawUser, userSet, rawPass, _ := u.userinfo()
	if (u.scheme != "http" && u.scheme != "https") || !userSet {
		return proxy, "", ""
	}
	host := u.hostname()
	if p, ok, err := u.port(); err == nil && ok && p != 0 {
		host = host + ":" + strconv.Itoa(p)
	}
	stripped := urlunsplit(u.scheme, host, u.path, u.query, u.fragment)
	return stripped, rawUser, rawPass
}

// ResolveWebRTCArgs turns --fingerprint-webrtc-ip=auto into the bare switch.
// Patch 0057 enables forced WebRTC by the switch's presence and never reads its
// value, so there is no exit IP to look up.
func ResolveWebRTCArgs(args []string) []string {
	idx := slices.Index(args, "--fingerprint-webrtc-ip=auto")
	if idx == -1 {
		return args
	}
	out := slices.Clone(args)
	out[idx] = "--fingerprint-webrtc-ip"
	return out
}

// assembleProxyURL builds a proxy URL from percent-encoded credentials and host
// parts. passPresent distinguishes user@host (false) from user:@host (true,
// empty password preserves the colon).
func assembleProxyURL(scheme, host string, hasPort bool, port int, encUser, encPass string, passPresent bool, path, params, query, fragment string) string {
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	userinfo := ""
	switch {
	case passPresent:
		userinfo = encUser + ":" + encPass + "@"
	case encUser != "":
		userinfo = encUser + "@"
	}
	netloc := userinfo + host
	if hasPort {
		netloc += ":" + strconv.Itoa(port)
	}
	return urlunparse(scheme, netloc, path, params, query, fragment)
}

package services

import (
	"fmt"
	"net/url"
)

// ParseProxyURL validates a proxy setting. An empty value means "no awsop
// proxy setting" and yields nil, which leaves HTTPS_PROXY and friends in effect.
func ParseProxyURL(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, nil
	}

	proxy, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("プロキシ URL を解析できません: %q", raw)
	}
	switch proxy.Scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return nil, fmt.Errorf("プロキシ URL は http://、https://、socks5://、socks5h:// のいずれかで始めてください: %q", raw)
	}
	if proxy.Host == "" {
		return nil, fmt.Errorf("プロキシ URL にホストがありません: %q", raw)
	}
	return proxy, nil
}

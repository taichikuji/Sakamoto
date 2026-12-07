//go:build voicesmoke

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

const radioGardenAPI = "https://radio.garden/api"

var errStationNotFound = errors.New("no radio station found")
var gardenSearchClient = &http.Client{
	Timeout:       8 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type gardenPage struct {
	Type  string      `json:"type"`
	Title string      `json:"title"`
	URL   string      `json:"url"`
	Href  string      `json:"href"`
	Page  *gardenPage `json:"page"`
}

func searchRadioGarden(ctx context.Context, client *http.Client, api, query string) (title, stream string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, api+"/search?"+url.Values{"q": {query}}.Encode(), nil)
	if err != nil {
		return "", "", err
	}
	res, err := client.Do(req)
	if err != nil {
		return "", "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("Radio Garden search returned HTTP %d", res.StatusCode)
	}
	var result struct {
		Hits struct {
			Hits []struct {
				Source gardenPage `json:"_source"`
			} `json:"hits"`
		} `json:"hits"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&result); err != nil {
		return "", "", err
	}
	for _, hit := range result.Hits.Hits {
		page := &hit.Source
		if page.Page != nil {
			page = page.Page
		}
		if page.Type != "channel" {
			continue
		}
		for _, href := range []string{page.URL, page.Href} {
			link, err := url.Parse(href)
			if err != nil || (link.Host != "" && link.Host != "radio.garden" && link.Host != "www.radio.garden") {
				continue
			}
			parts := strings.Split(strings.Trim(link.Path, "/"), "/")
			if len(parts) != 3 || parts[0] != "listen" || !validStationID(parts[2]) {
				continue
			}
			title := strings.TrimSpace(page.Title)
			if title == "" {
				title = "Radio Garden station"
			}
			return title, api + "/ara/content/listen/" + parts[2] + "/channel.mp3", nil
		}
	}
	return "", "", errStationNotFound
}

func validStationID(id string) bool {
	return len(id) > 0 && len(id) <= 64 && strings.IndexFunc(id, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_')
	}) < 0
}

// Radio Garden redirects to broadcaster-operated hosts. Validate resolved IPs
// and dial the checked address, including on every redirect, without a proxy.
func gardenStreamClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = dialPublicRadio
	return &http.Client{Transport: transport, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 || req.URL.User != nil || (req.URL.Scheme != "https" && req.URL.Scheme != "http") {
			return errors.New("unsupported radio redirect")
		}
		return nil
	}}
}

func dialPublicRadio(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	dialer := net.Dialer{Timeout: 5 * time.Second}
	err = errors.New("radio host has no public address")
	for _, ip := range ips {
		if !publicRadioIP(ip) {
			continue
		}
		var conn net.Conn
		conn, err = dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
	}
	return nil, err
}

var radioNonPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
}
var radioGlobalIPv6 = netip.MustParsePrefix("2000::/3")

func publicRadioIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || (!ip.Is4() && !radioGlobalIPv6.Contains(ip)) {
		return false
	}
	for _, prefix := range radioNonPublic {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

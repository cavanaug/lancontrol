// Package webmgmt provides the transport policy shared by web driver families.
package webmgmt

import (
	"errors"
	"net/http"
	"net/http/cookiejar"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

func Origin(target string, allowHTTP bool) (*url.URL, error) {
	if !strings.Contains(target, "://") {
		if address, err := netip.ParseAddr(target); err == nil && address.Is6() {
			target = "[" + target + "]"
		}
		scheme := "https"
		if allowHTTP {
			scheme = "http"
		}
		target = scheme + "://" + target
	}
	origin, err := url.Parse(target)
	if err != nil || origin.Hostname() == "" || origin.User != nil ||
		(origin.Path != "" && origin.Path != "/") || strings.ContainsAny(target, "?#") ||
		(origin.Scheme != "https" && origin.Scheme != "http") {
		return nil, errors.New("provide a hostname, IP address, or HTTP(S) origin")
	}
	if origin.Scheme == "http" && !allowHTTP {
		return nil, errors.New("plain HTTP requires --allow-http")
	}
	origin.Path = ""
	origin.RawPath = ""
	return origin, nil
}

func Client(shortConnections bool) (*http.Client, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DisableKeepAlives = shortConnections
	return &http.Client{
		Transport: transport,
		Jar:       jar,
		Timeout:   8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

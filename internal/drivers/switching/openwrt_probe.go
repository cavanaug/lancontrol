package switching

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

// openWrtSSHTarget uses the public LuCI landing page only to select a
// transport. The SSH driver verifies the host key and authenticated board.
func openWrtSSHTarget(ctx context.Context, target string) string {
	origin, err := webmgmt.Origin(target, true)
	if err != nil {
		return ""
	}
	client, err := webmgmt.Client(ctx, false)
	if err != nil {
		return ""
	}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, origin.String()+"/", nil)
	if err != nil {
		return ""
	}
	response, err := webmgmt.Do(client, request, "Probe OpenWrt")
	if err != nil {
		return ""
	}
	defer response.Body.Close()

	switch {
	case response.StatusCode == http.StatusOK:
		page, err := goquery.NewDocumentFromReader(io.LimitReader(response.Body, 16<<10))
		if err != nil {
			return ""
		}
		for _, link := range page.Find("a[href='cgi-bin/luci/'], a[href='/cgi-bin/luci/']").EachIter() {
			if strings.EqualFold(strings.Join(strings.Fields(link.Text()), " "), "LuCI - Lua Configuration Interface") {
				return openWrtSSHOrigin(origin.Hostname())
			}
		}
	case response.StatusCode >= 300 && response.StatusCode < 400:
		location, err := response.Location()
		if err == nil && location.User == nil && strings.EqualFold(location.Host, origin.Host) &&
			(location.Scheme == "http" || location.Scheme == "https") &&
			strings.TrimSuffix(location.Path, "/") == "/cgi-bin/luci" {
			return openWrtSSHOrigin(origin.Hostname())
		}
	}
	return ""
}

func openWrtSSHOrigin(host string) string {
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return (&url.URL{Scheme: "ssh", Host: host}).String()
}

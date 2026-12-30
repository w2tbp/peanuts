package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// FetchResponse is the streaming response returned by a Fetcher.
type FetchResponse struct {
	Body          io.ReadCloser
	ContentType   string
	ContentLength int64
}

// Fetcher retrieves one remote URL. HTTPFetcher is the production
// implementation; tests may inject a fake.
type Fetcher interface {
	Get(ctx context.Context, rawURL string) (*FetchResponse, error)
}

// HTTPFetcherOptions configures HTTPFetcher. AllowPrivate disables the SSRF
// private-address guard and must only be used by tests.
type HTTPFetcherOptions struct {
	Client       *http.Client
	Timeout      time.Duration
	AllowPrivate bool
}

// HTTPFetcher downloads over HTTPS with SSRF protection, redirect checks and a
// timeout. Non-HTTPS URLs and hostnames resolving to private/loopback/link-local
// addresses are rejected.
type HTTPFetcher struct {
	client       *http.Client
	allowPrivate bool
}

const defaultFetchTimeout = 120 * time.Second

func NewHTTPFetcher(opts HTTPFetcherOptions) *HTTPFetcher {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultFetchTimeout
	}
	f := &HTTPFetcher{allowPrivate: opts.AllowPrivate}
	var client *http.Client
	if opts.Client != nil {
		cp := *opts.Client
		client = &cp
		if client.Timeout <= 0 {
			client.Timeout = timeout
		}
	} else {
		dialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
		if !opts.AllowPrivate {
			dialer.Control = blockPrivateControl
		}
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.DialContext = dialer.DialContext
		client = &http.Client{Transport: transport, Timeout: timeout}
	}
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("media: too many redirects")
		}
		return validateFetchURL(req.Context(), req.URL.String(), f.allowPrivate)
	}
	f.client = client
	return f
}

func (f *HTTPFetcher) Get(ctx context.Context, rawURL string) (*FetchResponse, error) {
	target := normalizeURL(rawURL)
	if err := validateFetchURL(ctx, target, f.allowPrivate); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, fmt.Errorf("media: build request: %w", err)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("media: http status %d", resp.StatusCode)
	}
	return &FetchResponse{
		Body:          resp.Body,
		ContentType:   resp.Header.Get("Content-Type"),
		ContentLength: resp.ContentLength,
	}, nil
}

func validateFetchURL(ctx context.Context, rawURL string, allowPrivate bool) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("media: invalid url: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return errors.New("media: only https is allowed")
	}
	host := u.Hostname()
	if host == "" {
		return errors.New("media: url has no host")
	}
	if allowPrivate {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil {
		if isBlockedIP(ip) {
			return fmt.Errorf("media: blocked private address %s", host)
		}
		return nil
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return fmt.Errorf("media: resolve host: %w", err)
	}
	if len(addrs) == 0 {
		return fmt.Errorf("media: resolve host: no address for %s", host)
	}
	for _, addr := range addrs {
		if isBlockedIP(addr.IP) {
			return fmt.Errorf("media: blocked private address for %s", host)
		}
	}
	return nil
}

func blockPrivateControl(network, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil || isBlockedIP(ip) {
		return fmt.Errorf("media: blocked private address %s", address)
	}
	return nil
}

func isBlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil {
		ip = ip4
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() || ip.IsMulticast() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() {
		return true
	}
	if len(ip) == 4 {
		switch {
		case ip[0] == 100 && ip[1] >= 64 && ip[1] <= 127:
			return true // 100.64.0.0/10 CGNAT
		case ip[0] == 192 && ip[1] == 0 && ip[2] == 0:
			return true // 192.0.0.0/24
		case ip[0] == 198 && (ip[1] == 18 || ip[1] == 19):
			return true // 198.18.0.0/15
		case ip[0] >= 240:
			return true // 240.0.0.0/4 reserved
		}
	}
	return false
}

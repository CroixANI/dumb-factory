package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"dumb-factory/internal/fleet"
	"dumb-factory/internal/panel"
	"dumb-factory/internal/store"
)

const (
	repositoryPrefix   = "/r/"
	factoryTimeout     = 5 * time.Second
	factoryIdleTimeout = 30 * time.Second
	maxDashboardSize   = 64 << 20
)

var pageRepository = regexp.MustCompile(`<body [^>]*\bdata-repository="([^"]*)"`)

type factoryClient struct {
	http       *http.Client
	timeout    time.Duration
	interfaces func() ([]networkInterface, error)
}

type networkInterface struct {
	name  string
	index int
	addrs []net.Addr
}

func newFactoryClient() *factoryClient {
	return &factoryClient{
		timeout:    factoryTimeout,
		interfaces: localInterfaces,
		http: &http.Client{
			Transport: &http.Transport{
				DialContext:        (&net.Dialer{Timeout: factoryTimeout}).DialContext,
				DisableCompression: true,
				IdleConnTimeout:    factoryIdleTimeout,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func (c *factoryClient) close() { c.http.CloseIdleConnections() }

func (s *Server) serveRepository(w http.ResponseWriter, r *http.Request, repositories map[string]fleet.Repository) {
	owner, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.EscapedPath(), repositoryPrefix), "/")
	name, file, inside := strings.Cut(rest, "/")
	repo, listed := repositories[strings.ToLower(owner+"/"+name)]
	switch {
	case !listed:
		http.NotFound(w, r)
	case !inside:
		_, directory, _ := strings.Cut(repo.Name, "/")
		w.Header().Set("Location", directory+"/")
		w.WriteHeader(http.StatusTemporaryRedirect)
	case file == "":
		s.serveDashboard(w, r, repo)
	case "/"+file == panel.StatusPath:
		s.serveDashboardStatus(w, r, repo)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) serveDashboard(w http.ResponseWriter, r *http.Request, repo fleet.Repository) {
	body, err := s.factories.page(r.Context(), repo)
	if err != nil {
		body, err = store.ReadSharedFileUpTo(repo.ReportPath, maxDashboardSize)
	}
	switch {
	case errors.Is(err, fs.ErrNotExist):
		http.Error(w, "the factory has not saved a dashboard yet", http.StatusNotFound)
	case err != nil:
		s.warn(fmt.Errorf("saved dashboard of %s: %w", repo.Name, err))
		http.Error(w, "the saved dashboard cannot be read", http.StatusServiceUnavailable)
	default:
		panel.WriteResponse(w, r, htmlContent, body)
	}
}

func (s *Server) serveDashboardStatus(w http.ResponseWriter, r *http.Request, repo fleet.Repository) {
	body, err := s.factories.status(r.Context(), repo)
	if err != nil {
		http.Error(w, "the factory serves no live dashboard", http.StatusServiceUnavailable)
		return
	}
	panel.WriteResponse(w, r, jsonContent, body)
}

func (c *factoryClient) page(ctx context.Context, repo fleet.Repository) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	if _, err := c.verifiedStatus(ctx, repo); err != nil {
		return nil, err
	}
	body, err := c.fetch(ctx, repo, "/")
	if err != nil {
		return nil, err
	}
	match := pageRepository.FindSubmatch(body)
	if match == nil {
		return nil, errors.New("the dashboard page names no repository")
	}
	return body, requireRepository(string(match[1]), repo)
}

func requireRepository(name string, repo fleet.Repository) error {
	if !strings.EqualFold(strings.TrimSpace(name), repo.Name) {
		return fmt.Errorf("the dashboard address answers for %q", name)
	}
	return nil
}

func (c *factoryClient) status(ctx context.Context, repo fleet.Repository) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	return c.verifiedStatus(ctx, repo)
}

func (c *factoryClient) verifiedStatus(ctx context.Context, repo fleet.Repository) ([]byte, error) {
	body, err := c.fetch(ctx, repo, panel.StatusPath)
	if err != nil {
		return nil, err
	}
	var identity struct {
		Repository string `json:"repository"`
	}
	if err := json.Unmarshal(body, &identity); err != nil {
		return nil, fmt.Errorf("decode dashboard status: %w", err)
	}
	return body, requireRepository(identity.Repository, repo)
}

func (c *factoryClient) fetch(ctx context.Context, repo fleet.Repository, path string) ([]byte, error) {
	if repo.State != fleet.StateActive {
		return nil, errors.New("the factory is not active")
	}
	address, err := c.dialAddress(repo.DashboardAddr)
	if err != nil {
		return nil, err
	}
	target := url.URL{Scheme: "http", Host: address.String(), Path: path}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, err
	}
	response, err := c.http.Do(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK || response.Header.Get(panel.VersionHeader) == "" {
		return nil, fmt.Errorf("the dashboard address answers %s and is no dashboard", response.Status)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxDashboardSize+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxDashboardSize {
		return nil, errors.New("the dashboard exceeds the size limit")
	}
	return body, nil
}

func (c *factoryClient) dialAddress(recorded string) (netip.AddrPort, error) {
	address, err := netip.ParseAddrPort(recorded)
	if err != nil {
		return netip.AddrPort{}, fmt.Errorf("dashboard address: %w", err)
	}
	if address.Port() == 0 {
		return netip.AddrPort{}, errors.New("dashboard address has no port")
	}
	ip := address.Addr().Unmap()
	switch {
	case ip == netip.IPv4Unspecified():
		ip = netip.AddrFrom4([4]byte{127, 0, 0, 1})
	case ip.WithZone("") == netip.IPv6Unspecified():
		ip = netip.IPv6Loopback()
	}
	if !c.isLocal(ip) {
		return netip.AddrPort{}, fmt.Errorf("dashboard address %s is not on this machine", ip)
	}
	return netip.AddrPortFrom(ip, address.Port()), nil
}

func (c *factoryClient) isLocal(ip netip.Addr) bool {
	if ip.IsLoopback() {
		return true
	}
	if ip.IsLinkLocalUnicast() && ip.Is6() && ip.Zone() == "" {
		return false
	}
	interfaces, err := c.interfaces()
	return err == nil && slices.ContainsFunc(interfaces, func(network networkInterface) bool { return network.owns(ip) })
}

func (n networkInterface) owns(ip netip.Addr) bool {
	if zone := ip.Zone(); zone != "" && zone != n.name && zone != strconv.Itoa(n.index) {
		return false
	}
	return slices.ContainsFunc(n.addrs, func(addr net.Addr) bool {
		prefix, err := netip.ParsePrefix(addr.String())
		return err == nil && prefix.Addr().Unmap() == ip.WithZone("")
	})
}

func localInterfaces() ([]networkInterface, error) {
	found, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var interfaces []networkInterface
	for _, network := range found {
		if addrs, err := network.Addrs(); err == nil {
			interfaces = append(interfaces, networkInterface{name: network.Name, index: network.Index, addrs: addrs})
		}
	}
	return interfaces, nil
}

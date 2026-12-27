package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/lixenwraith/vif/internal/lifecycle"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/probe"
	link "github.com/lixenwraith/vif/pkg/network"
)

const (
	maxHealthResponse = 32 << 10
	// probePort is where a session answers its health and takes the router's orders.
	probePort = "7778"
)

type sessionHealth struct {
	Live      bool   `json:"live"`
	Ready     bool   `json:"ready"`
	Capacity  int    `json:"capacity"`
	Clock     string `json:"clock,omitempty"`
	ExpiresIn string `json:"expires_in,omitempty"`
	Guests    int    `json:"guests"`
	Bots      int    `json:"bots"`
	Phase     string `json:"phase,omitempty"`
	Tick      uint64 `json:"tick"`
	Map       string `json:"map,omitempty"`
	Build     string `json:"build,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

type healthProbe interface {
	probe(context.Context, string) (sessionHealth, error)
}

type podHealthProbe struct {
	client *http.Client
	port   string
}

// noRedirect is every client of the router's own: each reaches the one address it was
// given, and a redirect is reported as the status it is.
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func newPodHealthProbe(timeout time.Duration) *podHealthProbe {
	return &podHealthProbe{
		client: &http.Client{
			Timeout:       timeout,
			CheckRedirect: noRedirect,
			Transport: &http.Transport{
				Proxy:               nil,
				DialContext:         (&net.Dialer{Timeout: timeout}).DialContext,
				MaxIdleConns:        10,
				MaxIdleConnsPerHost: 2,
				IdleConnTimeout:     30 * time.Second,
			},
		},
		port: probePort,
	}
}

func (p *podHealthProbe) probe(ctx context.Context, podIP string) (sessionHealth, error) {
	if net.ParseIP(podIP) == nil {
		return sessionHealth{}, fmt.Errorf("invalid pod IP %q", podIP)
	}
	endpoint := "http://" + net.JoinHostPort(podIP, p.port) + "/health"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return sessionHealth{}, err
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return sessionHealth{}, transportFailure(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxHealthResponse))
		return sessionHealth{}, fmt.Errorf("health returned HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxHealthResponse+1))
	if err != nil {
		return sessionHealth{}, err
	}
	if len(data) > maxHealthResponse {
		return sessionHealth{}, fmt.Errorf("health response exceeds %d bytes", maxHealthResponse)
	}
	return parseHealth(data)
}

// transportFailure says why a probe got no answer without the pod address a
// transport error names, since the reason reaches the public session listing.
func transportFailure(err error) error {
	var netErr net.Error
	switch {
	case errors.As(err, &netErr) && netErr.Timeout():
		return errors.New("probe timed out")
	case errors.Is(err, syscall.ECONNREFUSED):
		return errors.New("probe refused")
	default:
		return errors.New("probe failed")
	}
}

func parseHealth(data []byte) (sessionHealth, error) {
	var result sessionHealth
	seenLive := false
	seenReady := false
	freeText := map[string]*string{"reason": &result.Reason, "build": &result.Build}
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		// The probe writes `live=<b> ready=<b>[ reason=<free text>]` on the first
		// line and one key=value per line after it, so a line holds any number of
		// fields, and free text — a reason, or a build such as "v0.1.0 (1154b8a6)" —
		// runs to the end of its line.
		for rest := line; rest != ""; {
			field, remainder, _ := strings.Cut(rest, " ")
			key, value, ok := strings.Cut(field, "=")
			if !ok || key == "" {
				return sessionHealth{}, fmt.Errorf("invalid health line %q", line)
			}
			if dst, free := freeText[key]; free {
				*dst = strings.TrimPrefix(rest, key+"=")
				break
			}
			rest = strings.TrimLeft(remainder, " ")
			switch key {
			case "live":
				parsed, err := strconv.ParseBool(value)
				if err != nil {
					return sessionHealth{}, fmt.Errorf("parse live: %w", err)
				}
				result.Live = parsed
				seenLive = true
			case "ready":
				parsed, err := strconv.ParseBool(value)
				if err != nil {
					return sessionHealth{}, fmt.Errorf("parse ready: %w", err)
				}
				result.Ready = parsed
				seenReady = true
			case "capacity":
				parsed, err := strconv.Atoi(value)
				if err != nil || parsed < 0 {
					return sessionHealth{}, fmt.Errorf("parse capacity %q", value)
				}
				result.Capacity = parsed
			case "clock":
				result.Clock = value
			case "expires_in":
				result.ExpiresIn = value
			case "guests":
				parsed, err := strconv.Atoi(value)
				if err != nil || parsed < 0 {
					return sessionHealth{}, fmt.Errorf("parse guests %q", value)
				}
				result.Guests = parsed
			case "bots":
				parsed, err := strconv.Atoi(value)
				if err != nil || parsed < 0 {
					return sessionHealth{}, fmt.Errorf("parse bots %q", value)
				}
				result.Bots = parsed
			case "phase":
				result.Phase = value
			case "map":
				result.Map = value
			case "tick":
				parsed, err := strconv.ParseUint(value, 10, 64)
				if err != nil {
					return sessionHealth{}, fmt.Errorf("parse tick: %w", err)
				}
				result.Tick = parsed
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return sessionHealth{}, err
	}
	if !seenLive || !seenReady {
		return sessionHealth{}, fmt.Errorf("health response is missing live or ready")
	}
	return result.bounded(), nil
}

// bounded is a report as the listing may show it, whoever wrote it, a pod or a player's
// own host: a word that is neither the lifetime's nor the probe's is dropped, as a map
// not WxH and a countdown that is no duration are, a count is a roster's, a tick one a
// page reads exactly, and a build and a reason are one printable line.
func (h sessionHealth) bounded() sessionHealth {
	phase := lifecycle.PhaseUnstarted
	for phase < lifecycle.PhaseExpired && phase.String() != h.Phase {
		phase++
	}
	if phase.String() != h.Phase {
		h.Phase = ""
	}
	if !slices.Contains([]string{probe.ClockStopped, probe.ClockPaused, probe.ClockRunning, probe.ClockStalled}, h.Clock) {
		h.Clock = ""
	}
	if !sizePattern.MatchString(h.Map) {
		h.Map = ""
	}
	if _, err := time.ParseDuration(h.ExpiresIn); err != nil {
		h.ExpiresIn = ""
	}
	h.Tick = min(h.Tick, maxListedTick)
	h.Capacity = min(max(h.Capacity, 0), parameter.MaxPlayers)
	h.Guests = min(max(h.Guests, 0), parameter.MaxPlayers)
	h.Bots = min(max(h.Bots, 0), h.Guests)
	h.Build, h.Reason = link.PlainLine(h.Build, link.PlainLineMax), link.PlainLine(h.Reason, link.PlainLineMax)
	return h
}

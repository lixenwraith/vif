package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/paths"
	link "github.com/lixenwraith/vif/pkg/network"
)

func main() {
	os.Exit(exitStatus(os.Args[1:], os.Stdout, os.Stderr))
}

// exitRefused is the status of words or settings refused, on which the router's unit
// does not restart it (RestartPreventExitStatus): they would be refused again.
const exitRefused = 78 // sysexits' EX_CONFIG

// refused is a word or setting the router, or load, will not run with, a file one names
// among them: the updater mends a unit stopped so, and no other.
type refused struct{ error }

func (r refused) Unwrap() error { return r.error }

// exitStatus runs the router, or load, and says how it ended: help asked for is
// success; load says why it stopped on stderr, the router in its JSON stop record.
func exitStatus(args []string, stdout, stderr io.Writer) int {
	logger := slog.New(slog.NewJSONHandler(stdout, nil))
	var err error
	// load stands games in at a running router, a level at a time (load.go).
	load := len(args) > 0 && args[0] == "load"
	if load {
		err = loadCommand(args[1:], stdout)
	} else {
		err = run(args, logger, stdout)
	}
	switch {
	case err == nil || errors.Is(err, flag.ErrHelp):
		return 0
	case load:
		fmt.Fprintf(stderr, "vif-router load: %v\n", err)
	default:
		logger.Error("router stopped", "error", err)
	}
	if errors.As(err, new(refused)) {
		return exitRefused
	}
	return 1
}

func run(args []string, logger *slog.Logger, stdout io.Writer) error {
	// keygen writes the seed -ticket-key names, once, for the updater to install.
	if len(args) == 1 && args[0] == "keygen" {
		fmt.Fprintln(stdout, network.NewKey().Seed())
		return nil
	}
	// settings prints what the router would run with, refusing what it would refuse.
	settings := len(args) > 0 && args[0] == "settings"
	if settings {
		args = args[1:]
	}
	cfg, err := parseConfig(args, stdout)
	if err != nil {
		return refused{err}
	}
	if settings {
		printSettings(stdout, cfg)
		return nil
	}
	var ticket network.Key
	if cfg.TicketKeyFile != "" {
		text, err := readKeyFile(cfg.TicketKeyFile)
		if err != nil {
			return refused{fmt.Errorf("ticket key: %w", err)}
		}
		if ticket, err = network.ParseKeySeed(string(text)); err != nil {
			return refused{fmt.Errorf("ticket key %s: %w", cfg.TicketKeyFile, err)}
		}
		cfg.Allocator.Workload.TicketKey = ticket.ID()
	}
	var routeTLS *tls.Config
	switch {
	case cfg.RouteCert != "":
		// The bytes checked are the bytes served, each file read once: the certificate's is
		// read as a key's where -route-key names none.
		var cert, key []byte
		if cfg.RouteKey == "" {
			cert, err = readKeyFile(cfg.RouteCert)
		} else if key, err = readKeyFile(cfg.RouteKey); err == nil {
			cert, err = paths.ReadFile(cfg.RouteCert)
		}
		if err != nil {
			return refused{fmt.Errorf("route certificate: %w", err)}
		}
		if routeTLS, err = link.LoadTLS(cert, key); err != nil {
			return refused{fmt.Errorf("route certificate %s: %w", cfg.RouteCert, err)}
		}
	case cfg.RouteSelfSign:
		// A certificate for this run alone, as vif -selfsign makes one: a dial takes
		// it as it is, or pins the fingerprint the sessions API hands out with each link.
		if routeTLS, err = link.SelfSignedTLS([]string{cfg.Allocator.JoinHost}); err != nil {
			return err
		}
		cfg.Allocator.DoorFingerprint = link.Fingerprint(routeTLS)
	}
	var accounts *identityClient
	if cfg.IdentityURL != "" {
		if accounts, err = newIdentityClient(cfg.IdentityURL, cfg.IntrospectURL, logger); err != nil {
			return err
		}
	}
	kube, err := newKubeClient(
		cfg.KubeAPI,
		cfg.Allocator.Workload.Namespace,
		cfg.KubeCAFile,
		cfg.KubeTokenFile,
		cfg.RequestTimeout,
	)
	if err != nil {
		return err
	}
	controller := newAllocator(kube, newPodHealthProbe(3*time.Second), cfg.Allocator)

	reconcileCtx, cancelReconcile := context.WithTimeout(context.Background(), 20*time.Second)
	reconciled, err := controller.reconcile(reconcileCtx)
	cancelReconcile()
	if err != nil {
		return fmt.Errorf("startup reconciliation: %w", err)
	}
	logger.Info("reconciled Kubernetes state",
		"jobs_deleted", reconciled.JobsDeleted,
		"services_deleted", reconciled.ServicesDeleted,
	)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	logStreamURL, err := url.Parse(cfg.LogStreamURL)
	if err != nil {
		return fmt.Errorf("parse log stream URL: %w", err)
	}
	held := newHolds(cfg.Allocator.RouteMax)
	joins := network.NewSiteLimiter(parameter.NetworkAdmitWindow, cfg.Allocator.ClientJoins, keysMin)
	// Doors runs publish through this router are reached at the front door's own
	// address, by the name the router gives them, as a pod is.
	var tunnels *network.TunnelHub
	if cfg.Allocator.Tunnels != 0 {
		tunnels = network.NewTunnelHub(cfg.Allocator.joinTarget, 0, cfg.Allocator.DoorsPerAddress)
		tunnels.LinkWeb(cfg.Allocator.webSocketURL)
	}
	watched := newAudiences(cfg.Allocator.Spectators, cfg.Allocator.SpectatorsPerAddress)
	whole := newCeiling(carryDefault, 0)
	room := newWaiting(waitingMin, waitingShare)
	handler := newAPIServer(controller, logger, logStreamURL, cfg.Allocator, held, joins)
	handler.edge = cfg.RouteProxyFrom
	handler.routeDoors(tunnels)
	handler.showSessions(watched)
	handler.carryUnder(whole)
	handler.waitIn(room)
	handler.admitWith(ticket)
	handler.serveAccounts(accounts)
	leaves := &edgeLeaves{path: cfg.RouteLeavesFile, log: logger}
	handler.behindEdge(leaves)
	if ticket.Valid() {
		handler.announcer = newAnnouncer(controller.sessionPods, ticket, logger)
	}
	// The ceiling, the doors and the budgets' tables are what the node gives, read
	// before the router listens and again as it runs.
	node := newResources(int64(cfg.Allocator.Carry)<<20, cfg.Allocator.Tunnels, logger)
	node.whole, node.tunnels, node.room = whole, tunnels, room
	node.budgets = []*network.AdmissionLimiter{joins, handler.creates, handler.attempts}
	node.settle()
	server := &http.Server{
		Addr:              cfg.Listen,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      createDeadline(cfg),
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
		ConnState:         handler.countConn,
		BaseContext: func(net.Listener) context.Context {
			// Cancel in-flight allocations before Shutdown waits, so their
			// background rollback can finish inside TimeoutStopSec.
			return ctx
		},
	}

	// Bound here rather than inside Serve, so a port already taken is an error this
	// returns and so readiness can be announced once both sockets exist.
	listener, err := listen(cfg.Listen)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.Listen, err)
	}
	routeListener, err := listen(cfg.RouteListen)
	if err != nil {
		_ = listener.Close()
		return fmt.Errorf("listen on %s: %w", cfg.RouteListen, err)
	}
	defer routeListener.Close()

	errCh := make(chan error, 1)
	go func() {
		logger.Info("router listening", "address", cfg.Listen, "route", cfg.RouteListen,
			"image", cfg.Allocator.Workload.Image, "proxy_protocol", cfg.RouteProxyProtocol,
			"proxy_from", cfg.settings.Lookup("route-proxy-from").Value.String(),
			"route_tls", routeTLS != nil, "door_fingerprint", cfg.Allocator.DoorFingerprint,
			"edge_leaves", len(leaves.read()),
			"tickets", ticket.Valid(), "accounts", accounts != nil, "spectators", cfg.Allocator.Spectators,
			"host_target", cfg.Allocator.HostTarget)
		errCh <- server.Serve(listener)
	}()
	frontDoor := newTCPRouter(controller, held, joins, logger)
	frontDoor.tunnels, frontDoor.audiences, frontDoor.ceiling, frontDoor.waiting = tunnels, watched, whole, room
	// A player's own host publishes at the front door alone, its new game charged as
	// the API charges a create.
	frontDoor.hostTarget, frontDoor.creates = cfg.Allocator.HostTarget, handler.creates
	frontDoor.ticket, frontDoor.proxyProtocol, frontDoor.tls = ticket, cfg.RouteProxyProtocol, routeTLS
	frontDoor.proxyFrom = cfg.RouteProxyFrom
	frontDoor.accounts, frontDoor.edge = accounts, leaves
	go frontDoor.serve(routeListener)
	keeping, stopKeeping := context.WithCancel(context.Background())
	defer stopKeeping()
	kept := make(chan struct{})
	go func() {
		defer close(kept)
		controller.keep(keeping, logger)
	}()
	if handler.announcer != nil {
		go handler.announcer.watch(keeping)
	}
	go node.follow(keeping)
	notifyReady(logger)

	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case <-ctx.Done():
		_ = routeListener.Close()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		// The standing sessions go with their keeper, as an update needs the fleet empty.
		stopKeeping()
		<-kept
		removed := make(chan error, 1)
		go func() { removed <- controller.removeStanding(shutdownCtx) }()
		if err := server.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("HTTP shutdown: %w", err)
		}
		if err := <-removed; err != nil {
			logger.Warn("standing sessions not removed", "error", err)
		}
		if err := <-errCh; !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}

// notifyReady answers systemd's Type=notify, so `systemctl start` returns when the
// router answers rather than when it forked — every caller that restarts it then
// probes it was racing the bind. Outside systemd NOTIFY_SOCKET is unset and this
// does nothing.
func notifyReady(logger *slog.Logger) {
	name := os.Getenv("NOTIFY_SOCKET")
	if name == "" {
		return
	}
	if strings.HasPrefix(name, "@") {
		name = "\x00" + name[1:] // abstract namespace
	}
	conn, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: name, Net: "unixgram"})
	if err == nil {
		defer conn.Close()
		_, err = conn.Write([]byte("READY=1"))
	}
	if err != nil {
		// Not fatal here: the unit's start timeout is what reports it, and failing
		// a bound listener over an unsent datagram would be the worse answer.
		logger.Warn("systemd readiness notification failed", "error", err)
	}
}

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata"

	"dumb-factory/internal/fleet"
	"dumb-factory/internal/hub"
	"dumb-factory/internal/store"
)

type fleetOutput interface {
	Publish(*fleet.Snapshot)
}

const hubUsage = "hub --ui <host:port> [--time-zone <IANA name>] [--quiet-hours <HH:MM-HH:MM>]"

func runHubCLI(args []string, interval time.Duration) int {
	var misplaced string
	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "config", "debug", "once", "slots", "ui":
			misplaced = f.Name
		}
	})
	flags := flag.NewFlagSet("hub", flag.ContinueOnError)
	flags.Usage = func() {
		_, _ = fmt.Fprintln(flags.Output(), "Usage: dumb-factory "+hubUsage)
	}
	addr := flags.String("ui", "", "serve the overview of all factories on this host:port")
	var schedule hub.Schedule
	flags.Func("time-zone", "show statistics in this IANA time zone", schedule.SetTimeZone)
	flags.Func("quiet-hours", "leave human waits in this daily range out of adjusted times", schedule.SetQuietHours)
	if misplaced != "" {
		_, _ = fmt.Fprintf(flags.Output(), "hub cannot follow --%s; it accepts only --ui, --time-zone and --quiet-hours after the command\n", misplaced)
		flags.Usage()
		return exitUsage
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if flags.NArg() > 0 {
		_, _ = fmt.Fprintf(flags.Output(), "unexpected argument %+q\n", flags.Arg(0))
		flags.Usage()
		return exitUsage
	}
	if err := validateUIAddr(*addr); err != nil {
		_, _ = fmt.Fprintln(flags.Output(), err)
		flags.Usage()
		return exitUsage
	}

	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))
	slog.SetDefault(logger)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := runHub(ctx, logger, *addr, schedule, interval); err != nil {
		logger.Error("hub failed", "err", err)
		return exitFailure
	}
	logger.Info("hub stopped")
	return exitOK
}

func runHub(ctx context.Context, logger *slog.Logger, addr string, schedule hub.Schedule, interval time.Duration) error {
	root, err := store.StateRoot()
	if err != nil {
		return fmt.Errorf("resolve state directory: %w", err)
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", addr, err)
	}
	warn := func(err error) { logger.Warn("hub", "err", err) }
	overview := hub.NewServer(userHome(), schedule, warn)
	readerCtx, stopReaders := context.WithCancel(ctx)
	var readers sync.WaitGroup
	readers.Add(3)
	go func() {
		defer readers.Done()
		publishFleet(readerCtx, fleet.NewReader(root, fleet.Options{Warn: warn, Interval: interval}), overview)
	}()
	go func() {
		defer readers.Done()
		warnStatistics := func(err error) { warn(fmt.Errorf("statistics: %w", err)) }
		fleet.NewStatisticsReader(root, fleet.Options{Warn: warnStatistics, Interval: interval}).Run(readerCtx, overview.PublishStatistics)
	}()
	go func() {
		defer readers.Done()
		warnSessions := func(err error) { warn(fmt.Errorf("sessions: %w", err)) }
		fleet.NewSessionReader(root, fleet.Options{Warn: warnSessions, Interval: interval}).Run(readerCtx, overview.PublishSessions)
	}()
	defer func() {
		stopReaders()
		readers.Wait()
	}()
	logger.Info("hub listening", "addr", listener.Addr().String(), "state_dir", root)
	return overview.Serve(ctx, listener)
}

func publishFleet(ctx context.Context, reader *fleet.Reader, outputs ...fleetOutput) {
	reader.Run(ctx, func(snap *fleet.Snapshot) {
		for _, output := range outputs {
			output.Publish(snap)
		}
	})
}

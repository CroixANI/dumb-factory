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
	"syscall"

	"dumb-factory/internal/fleet"
	"dumb-factory/internal/hub"
	"dumb-factory/internal/store"
)

type fleetOutput interface {
	Publish(*fleet.Snapshot)
}

func runHubCLI(args []string) int {
	var misplaced string
	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "config", "debug", "once", "slots", "ui":
			misplaced = f.Name
		}
	})
	flags := flag.NewFlagSet("hub", flag.ContinueOnError)
	flags.Usage = func() {
		_, _ = fmt.Fprintln(flags.Output(), "Usage: dumb-factory hub --ui <host:port>")
	}
	addr := flags.String("ui", "", "serve the overview of all factories on this host:port")
	if misplaced != "" {
		_, _ = fmt.Fprintf(flags.Output(), "hub cannot follow --%s; it accepts only --ui after the command\n", misplaced)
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
	if err := runHub(ctx, logger, *addr); err != nil {
		logger.Error("hub failed", "err", err)
		return exitFailure
	}
	logger.Info("hub stopped")
	return exitOK
}

func runHub(ctx context.Context, logger *slog.Logger, addr string) error {
	root, err := store.StateRoot()
	if err != nil {
		return fmt.Errorf("resolve state directory: %w", err)
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", addr, err)
	}
	warn := func(err error) { logger.Warn("hub", "err", err) }
	overview := hub.NewServer(userHome(), warn)
	readerCtx, stopReader := context.WithCancel(ctx)
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		publishFleet(readerCtx, fleet.NewReader(root, fleet.Options{Warn: warn}), overview)
	}()
	defer func() {
		stopReader()
		<-readerDone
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

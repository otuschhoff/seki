package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/otuschhoff/seki/internal/apppush"
	"github.com/otuschhoff/seki/internal/TermProto"
	"github.com/otuschhoff/seki/internal/config"
	"github.com/otuschhoff/seki/internal/helperxml"
	"github.com/otuschhoff/seki/internal/observability"
	"github.com/otuschhoff/seki/internal/orders"
	"github.com/otuschhoff/seki/internal/pcapverify"
	"github.com/otuschhoff/seki/internal/sim"
)

// version is the semantic release version (override via -ldflags "-X main.version=...").
var version = "0.0.3"

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	sub := os.Args[1]
	args := os.Args[2:]

	var err error
	switch sub {
	case "run":
		err = cmdRun(args)
	case "init-config":
		err = cmdInitConfig(args)
	case "validate-config":
		err = cmdValidateConfig(args)
	case "import-ini":
		err = cmdImportINI(args)
	case "verify-pcap":
		err = cmdVerifyPCAP(args)
	case "sim-terminal":
		err = cmdSimTerminal(args)
	case "version", "-v", "--version":
		fmt.Printf("seki %s\n", version)
		return
	case "-h", "--help", "help":
		usage()
		return
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", sub)
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "seki: %v\n", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintf(os.Stderr, `Usage: seki <command> [flags]

Commands:
  run              Run the unified Seki Server + Helper daemon
  init-config      Write default STREAM01 JSON config to stdout or -out
  validate-config  Validate a JSON configuration file
  import-ini       Convert a stream*.ini stream file into JSON config (redacts passwords)
  verify-pcap      Decode & re-encode UDP 30464 frames from a .pcap/.pcapng capture
  sim-terminal     Run a simulated TermProto UDP terminal for local testing
  version          Print seki version
`)
}

func cmdRun(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	cfgPath := fs.String("config", "seki.json", "Path to JSON config file")
	readOnly := fs.Bool("read-only-terminals", false, "Safety flag: suppress all outbound DataEleven/Reset packets to terminals")
	jsonLogs := fs.Bool("json-logs", true, "Emit structured JSON logs via log/slog")
	if err := fs.Parse(args); err != nil {
		return err
	}

	var handler slog.Handler
	if *jsonLogs {
		handler = slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo})
	} else {
		handler = slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo})
	}
	logger := slog.New(handler)

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	if *readOnly {
		cfg.ReadOnly = true
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pushClient, err := apppush.NewClient(cfg.AppPush, cfg.DataDir, logger)
	if err != nil {
		return err
	}
	engine, err := TermProto.NewEngine(cfg, pushClient.HandleBooking, logger)
	if err != nil {
		return err
	}
	store, err := orders.NewStore(filepath.Join(cfg.DataDir, "orders.json"))
	if err != nil {
		return err
	}
	mgr := orders.NewManager(cfg, store, engine, logger)
	helperSrv := helperxml.NewServer(cfg.HelperListen, mgr, mgr, logger)
	obsSrv := observability.NewServer(cfg.MetricsAddr, mgr, mgr, pushClient, logger)

	pushClient.Start(ctx)
	if err := engine.Start(ctx); err != nil {
		return err
	}
	mgr.Start(ctx)
	if err := helperSrv.Start(ctx); err != nil {
		return err
	}
	if err := obsSrv.Start(); err != nil {
		return err
	}

	logger.Info("seki started", "client", cfg.ClientName, "stream", cfg.StreamName, "read_only", cfg.ReadOnly)
	<-ctx.Done()
	logger.Info("shutdown signal received; draining cleanly")

	shutCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	_ = helperSrv.Stop()
	mgr.Stop()
	_ = engine.Stop(shutCtx)
	pushClient.Stop()
	_ = obsSrv.Stop(shutCtx)
	logger.Info("seki stopped cleanly")
	return nil
}

func cmdInitConfig(args []string) error {
	fs := flag.NewFlagSet("init-config", flag.ContinueOnError)
	outPath := fs.String("out", "", "Write config to file (default stdout)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(config.DefaultConfig(), "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if *outPath == "" {
		_, err = os.Stdout.Write(raw)
		return err
	}
	return os.WriteFile(*outPath, raw, 0o640)
}

func cmdValidateConfig(args []string) error {
	fs := flag.NewFlagSet("validate-config", flag.ContinueOnError)
	cfgPath := fs.String("config", "seki.json", "Path to JSON config file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	fmt.Printf("OK: %s/%s with %d configured terminal(s)\n", cfg.ClientName, cfg.StreamName, len(cfg.Terminals))
	return nil
}

func cmdImportINI(args []string) error {
	fs := flag.NewFlagSet("import-ini", flag.ContinueOnError)
	iniPath := fs.String("ini", "", "Path to legacy stream*.ini file")
	client := fs.String("client", "EXAMPLE", "Client name")
	stream := fs.String("stream", "STREAM01", "Stream name")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *iniPath == "" {
		return fmt.Errorf("-ini path is required")
	}
	cfg, err := config.ImportStreamINI(*iniPath, *client, *stream)
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(raw))
	return nil
}

func cmdVerifyPCAP(args []string) error {
	fs := flag.NewFlagSet("verify-pcap", flag.ContinueOnError)
	file := fs.String("file", "", "Path to .pcap or .pcapng capture")
	port := fs.Uint("port", 30464, "TermProto UDP port to filter")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *file == "" {
		return fmt.Errorf("-file is required")
	}
	rep, err := pcapverify.VerifyFile(*file, uint16(*port))
	if err != nil {
		return err
	}
	raw, _ := json.MarshalIndent(rep, "", "  ")
	fmt.Println(string(raw))
	if len(rep.DecodeErrors) > 0 || len(rep.Mismatches) > 0 {
		return fmt.Errorf("verification failed: %d decode errors, %d mismatches", len(rep.DecodeErrors), len(rep.Mismatches))
	}
	return nil
}

func cmdSimTerminal(args []string) error {
	fs := flag.NewFlagSet("sim-terminal", flag.ContinueOnError)
	listen := fs.String("listen", "127.0.0.1:0", "Local UDP bind address")
	server := fs.String("server", "127.0.0.1:30464", "Target seki UDP address")
	booking := fs.String("booking", "", "Optional DataEight booking record to send after ConfigRequest")
	if err := fs.Parse(args); err != nil {
		return err
	}
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	t, err := sim.NewTerminal(*listen, *server, logger)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	t.Start(ctx)
	defer t.Stop()

	if err := t.SendConfigRequest(1); err != nil {
		return err
	}
	if *booking != "" {
		time.Sleep(150 * time.Millisecond)
		if _, err := t.SendBooking(*booking); err != nil {
			return err
		}
	}
	logger.Info("sim-terminal running; press Ctrl-C to stop")
	<-ctx.Done()
	return nil
}

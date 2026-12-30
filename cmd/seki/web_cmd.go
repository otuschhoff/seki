package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"runtime/debug"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/control"
	"github.com/otuschhoff/seki/internal/fsutil"
	"github.com/otuschhoff/seki/logging"
	"github.com/otuschhoff/seki/web"
)

const (
	defaultWebConfigFile = "sekiweb.yaml"
	httpReadHeaderTO     = 5 * time.Second
	httpReadTO           = 15 * time.Second
	httpWriteTO          = 30 * time.Second
	httpIdleTO           = 60 * time.Second
	httpShutdownTO       = 10 * time.Second
)

type webFlags struct {
	cfgPath     string
	socket      string
	foreground  bool
	logLevel    string
	logFormat   string
	showVersion bool
}

func newWebCmd() *cobra.Command {
	var f webFlags
	cmd := &cobra.Command{
		Use:           cmdWeb,
		Short:         "Run the web administration UI standalone (or init/validate its config)",
		GroupID:       groupDaemon,
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if f.showVersion {
				_, err := fmt.Fprintf(cmd.OutOrStdout(), "seki %s\n", version)
				if err != nil {
					return fmt.Errorf("write version: %w", err)
				}
				return nil
			}
			return runService(f.foreground, func(ctx context.Context, notifyReady func(string, func(context.Context) error)) error {
				return runWebServer(ctx, f, notifyReady)
			})
		},
	}

	cmd.PersistentFlags().StringVarP(&f.cfgPath, "config", "c", defaultWebConfigFile, "Path to sekiweb JSON or YAML configuration file")
	cmd.Flags().StringVar(&f.socket, "socket", "", "Override sekid local control IPC path (Unix socket or Windows named pipe)")
	cmd.Flags().BoolVarP(&f.foreground, "foreground", "f", false, "Run directly in foreground without systemd/Windows Service integration")
	cmd.Flags().StringVar(&f.logLevel, "log-level", "", "Override log level: debug, info, warn, error")
	cmd.Flags().StringVar(&f.logFormat, "log-format", "", "Override log format: json, text")
	cmd.Flags().BoolVar(&f.showVersion, "version", false, "Print seki version and exit")

	cmd.AddCommand(
		newInitConfigCmd(),
		newValidateConfigCmd(&f),
	)
	return cmd
}

func newInitConfigCmd() *cobra.Command {
	var (
		outPath string
		format  string
	)
	cmd := &cobra.Command{
		Use:   "init-config",
		Short: "Write default sekiweb configuration (YAML or JSON) to stdout or --out",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return writeWebConfig(cmd, web.DefaultConfig(), format, outPath)
		},
	}
	cmd.Flags().StringVarP(&outPath, "out", "o", "", "Output file path (default stdout; .yaml/.yml selects YAML)")
	cmd.Flags().StringVar(&format, "format", "", "Output format: yaml or json (default inferred from --out or yaml)")
	return cmd
}

func newValidateConfigCmd(f *webFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "validate-config",
		Short: "Validate a sekiweb JSON or YAML configuration file",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := web.LoadConfig(f.cfgPath)
			if err != nil {
				return fmt.Errorf("validate sekiweb config: %w", err)
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "OK: sekiweb %s (auth=%s, url=%s)\n",
				cfg.ListenAddr, cfg.Auth.Mode, cfg.ExternalURL)
			if err != nil {
				return fmt.Errorf("write validation result: %w", err)
			}
			return nil
		},
	}
}

func writeWebConfig(cmd *cobra.Command, cfg web.Config, format, outPath string) error {
	f := strings.ToLower(strings.TrimSpace(format))
	if f == "" {
		if outPath == "" || config.IsYAMLPath(outPath) {
			f = "yaml"
		} else {
			f = "json"
		}
	}
	var (
		raw []byte
		err error
	)
	switch f {
	case "yaml", "yml":
		raw, err = config.MarshalYAML(cfg)
	case "json":
		raw, err = json.MarshalIndent(cfg, "", "  ")
		if err == nil {
			raw = append(raw, '\n')
		}
	default:
		return fmt.Errorf("unsupported config format %q (want yaml or json)", format)
	}
	if err != nil {
		return fmt.Errorf("marshal %s config: %w", f, err)
	}
	if outPath == "" {
		if _, err := cmd.OutOrStdout().Write(raw); err != nil {
			return fmt.Errorf("write config output: %w", err)
		}
		return nil
	}
	perm := fsutil.FilePerm
	if info, statErr := os.Stat(outPath); statErr == nil {
		if existing := info.Mode().Perm() & fsutil.FilePerm; existing != 0 {
			perm = existing
		}
	}
	if err := fsutil.AtomicWriteFile(outPath, raw, perm); err != nil {
		return fmt.Errorf("write config file %q: %w", outPath, err)
	}
	return nil
}

func applyLogOverrides(base config.LoggingConfig, f webFlags) config.LoggingConfig {
	logCfg := base
	if f.foreground {
		if f.logFormat == "" && logCfg.Format == "" {
			logCfg.Format = formatText
		}
		logCfg.OSLog = false
	}
	if f.logLevel != "" {
		logCfg.Level = f.logLevel
	}
	if f.logFormat != "" {
		logCfg.Format = f.logFormat
	}
	return logCfg
}

func runWebServer(ctx context.Context, f webFlags, notifyReady func(string, func(context.Context) error)) error {
	cfg, err := web.LoadConfig(f.cfgPath)
	if err != nil {
		return fmt.Errorf("load sekiweb config: %w", err)
	}

	//nolint:contextcheck // logging.Setup initializes static sinks before server lifecycle begins
	logger, closeLog, err := logging.Setup(applyLogOverrides(cfg.Logging, f), os.Stderr)
	if err != nil {
		return fmt.Errorf("setup logging: %w", err)
	}
	defer func() { _ = closeLog() }()
	slog.SetDefault(logger)

	if cfg.TLS.AllowInsecureHTTP && !cfg.IsLoopbackListenAddr() {
		logger.WarnContext(ctx, "sekiweb running with tls.allow_insecure_http=true on non-loopback address", "listen_addr", cfg.ListenAddr)
	}
	if !web.AssetsBuilt() {
		logger.WarnContext(ctx, "sekiweb started without built Svelte frontend assets", "hint", web.ErrAssetsNotBuilt.Error())
	}

	endpoint := resolveControlEndpoint(f.socket, cfg.ControlSocket)
	ctrlClient := control.NewClient(endpoint)
	defer ctrlClient.Close()

	webSrv, err := web.NewServer(ctx, web.ServerOptions{
		Config:  cfg,
		Control: ctrlClient,
		Assets:  web.Assets(),
		Version: version,
		Logger:  logger,
	})
	if err != nil {
		return fmt.Errorf("init sekiweb server: %w", err)
	}
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), httpShutdownTO)
		_ = webSrv.Close(shutCtx)
		cancel()
	}()

	ln, tlsCfg, err := listenWebListener(ctx, cfg)
	if err != nil {
		return err
	}

	srv := &http.Server{
		Handler:           webSrv.Handler(),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		TLSConfig:         tlsCfg,
		ReadHeaderTimeout: httpReadHeaderTO,
		ReadTimeout:       httpReadTO,
		WriteTimeout:      httpWriteTO,
		IdleTimeout:       httpIdleTO,
	}

	serveErrCh := make(chan error, 1)
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				serveErrCh <- fmt.Errorf("panic in sekiweb HTTP serve loop: %v\n%s", rec, string(debug.Stack()))
			}
		}()
		err := srv.Serve(ln)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErrCh <- err
			return
		}
		serveErrCh <- nil
	}()

	boundAddr := ln.Addr().String()
	logger.InfoContext(ctx, "sekiweb started",
		"version", version,
		"listen_addr", boundAddr,
		"control_socket", endpoint,
		"auth_mode", string(cfg.Auth.Mode),
		"tls", !cfg.TLS.AllowInsecureHTTP,
		"assets_built", web.AssetsBuilt(),
	)
	if notifyReady != nil {
		notifyReady(fmt.Sprintf("sekiweb listening on %s (ipc=%s)", boundAddr, endpoint), func(context.Context) error {
			return nil
		})
	}

	select {
	case <-ctx.Done():
		logger.InfoContext(ctx, "sekiweb shutting down")
		shutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), httpShutdownTO)
		defer cancel()
		if serr := srv.Shutdown(shutCtx); serr != nil {
			_ = srv.Close()
			return fmt.Errorf("shutdown sekiweb HTTP server: %w", serr)
		}
		return <-serveErrCh
	case serr := <-serveErrCh:
		if serr != nil {
			return fmt.Errorf("serve sekiweb HTTP: %w", serr)
		}
		return nil
	}
}

type embeddedWebServer struct {
	addr       string
	httpSrv    *http.Server
	webSrv     *web.Server
	ctrlClient *control.Client
	errCh      chan error
}

func startEmbeddedWebServer(ctx context.Context, cfgPath, controlEndpoint string, logger *slog.Logger) (*embeddedWebServer, error) {
	cfg, err := web.LoadConfig(cfgPath)
	if err != nil {
		return nil, fmt.Errorf("load web config %q: %w", cfgPath, err)
	}
	if cfg.TLS.AllowInsecureHTTP && !cfg.IsLoopbackListenAddr() {
		logger.WarnContext(ctx, "embedded web UI running with tls.allow_insecure_http=true on non-loopback address", "listen_addr", cfg.ListenAddr)
	}
	if !web.AssetsBuilt() {
		logger.WarnContext(ctx, "embedded web UI started without built frontend assets", "hint", web.ErrAssetsNotBuilt.Error())
	}

	endpoint := resolveControlEndpoint(controlEndpoint, cfg.ControlSocket)
	ctrlClient := control.NewClient(endpoint)

	webSrv, err := web.NewServer(ctx, web.ServerOptions{
		Config:  cfg,
		Control: ctrlClient,
		Assets:  web.Assets(),
		Version: version,
		Logger:  logger,
	})
	if err != nil {
		ctrlClient.Close()
		return nil, fmt.Errorf("init embedded web server: %w", err)
	}

	ln, tlsCfg, err := listenWebListener(ctx, cfg)
	if err != nil {
		_ = webSrv.Close(context.WithoutCancel(ctx))
		ctrlClient.Close()
		return nil, err
	}

	httpSrv := &http.Server{
		Handler:           webSrv.Handler(),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		TLSConfig:         tlsCfg,
		ReadHeaderTimeout: httpReadHeaderTO,
		ReadTimeout:       httpReadTO,
		WriteTimeout:      httpWriteTO,
		IdleTimeout:       httpIdleTO,
	}

	errCh := make(chan error, 1)
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				errCh <- fmt.Errorf("panic in embedded web serve loop: %v\n%s", rec, string(debug.Stack()))
			}
		}()
		serveErr := httpSrv.Serve(ln)
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
			return
		}
		errCh <- nil
	}()

	boundAddr := ln.Addr().String()
	logger.InfoContext(ctx, "sekiweb started",
		"version", version,
		"embedded", true,
		"listen_addr", boundAddr,
		"control_socket", endpoint,
		"auth_mode", string(cfg.Auth.Mode),
		"tls", !cfg.TLS.AllowInsecureHTTP,
		"assets_built", web.AssetsBuilt(),
	)
	return &embeddedWebServer{
		addr:       boundAddr,
		httpSrv:    httpSrv,
		webSrv:     webSrv,
		ctrlClient: ctrlClient,
		errCh:      errCh,
	}, nil
}

func (e *embeddedWebServer) Stop(ctx context.Context) error {
	var errs []error
	if err := e.httpSrv.Shutdown(ctx); err != nil {
		_ = e.httpSrv.Close()
		errs = append(errs, fmt.Errorf("shutdown embedded HTTP server: %w", err))
	}
	if err := e.webSrv.Close(ctx); err != nil {
		errs = append(errs, fmt.Errorf("close embedded web resources: %w", err))
	}
	e.ctrlClient.Close()
	return errors.Join(errs...)
}

func listenWebListener(ctx context.Context, cfg web.Config) (net.Listener, *tls.Config, error) {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", cfg.ListenAddr)
	if err != nil {
		return nil, nil, fmt.Errorf("listen %q: %w", cfg.ListenAddr, err)
	}
	if cfg.TLS.AllowInsecureHTTP {
		return ln, nil, nil
	}
	cert, certErr := tls.LoadX509KeyPair(cfg.TLS.CertFile, cfg.TLS.KeyFile)
	if certErr != nil {
		_ = ln.Close()
		return nil, nil, fmt.Errorf("load TLS keypair: %w", certErr)
	}
	tlsCfg := &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{cert},
	}
	return tls.NewListener(ln, tlsCfg), tlsCfg, nil
}

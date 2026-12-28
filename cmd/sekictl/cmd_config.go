package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/internal/fsutil"
)

func newConfigCmd(opts *rootOpts) *cobra.Command {
	parent := &cobra.Command{
		Use:     groupConfig,
		Aliases: []string{"cfg"},
		Short:   "Initialize, import, validate, and convert seki configuration files",
		GroupID: groupConfig,
	}
	parent.AddCommand(
		newConfigInitCmd(),
		newConfigImportCmd(),
		newConfigValidateCmd(opts),
		newConfigConvertCmd(),
	)
	return parent
}

func writeConfigOutput(cmd *cobra.Command, v any, format, outPath string) error {
	f := strings.ToLower(strings.TrimSpace(format))
	if f == "" {
		if config.IsYAMLPath(outPath) {
			f = formatYAML
		} else {
			f = formatJSON
		}
	}
	var (
		raw []byte
		err error
	)
	switch f {
	case formatYAML, "yml":
		raw, err = config.MarshalYAML(v)
	case formatJSON:
		raw, err = json.MarshalIndent(v, "", "  ")
		if err == nil {
			raw = append(raw, '\n')
		}
	default:
		return fmt.Errorf("unsupported config format %q (want json or yaml)", format)
	}
	if err != nil {
		return fmt.Errorf("marshal %s config: %w", f, err)
	}
	if outPath == "" {
		if _, err = cmd.OutOrStdout().Write(raw); err != nil {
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

func newConfigInitCmd() *cobra.Command {
	var (
		outPath string
		format  string
	)
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Write default STREAM01 config (JSON or YAML) to stdout or --out",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return writeConfigOutput(cmd, config.DefaultConfig(), format, outPath)
		},
	}
	cmd.Flags().StringVarP(&outPath, "out", "o", "", "Write config to file (default stdout; .yaml/.yml selects YAML automatically)")
	cmd.Flags().StringVar(&format, "format", "", "Output format: json or yaml (default: inferred from --out or json)")
	return cmd
}

func newConfigValidateCmd(opts *rootOpts) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "validate",
		Short: "Validate a seki JSON or YAML configuration file",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfgPath := resolveConfigPath(opts.configPath)
			if cfgPath == "" {
				cfgPath = defaultConfigFile
			}
			cfg, err := config.Load(cfgPath)
			if err != nil {
				return fmt.Errorf("validate config %q: %w", cfgPath, err)
			}
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "OK: %s/%s with %d configured terminal(s)\n", cfg.ClientName, cfg.StreamName, len(cfg.Terminals)); err != nil {
				return fmt.Errorf("write validation result: %w", err)
			}
			return nil
		},
	}
	return cmd
}

func newConfigImportCmd() *cobra.Command {
	var (
		iniPath string
		client  string
		stream  string
		format  string
		outPath string
	)
	cmd := &cobra.Command{
		Use:   "import",
		Short: "Convert a stream*.ini stream file into JSON or YAML config (strips passwords)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.ImportStreamINI(iniPath, client, stream)
			if err != nil {
				return fmt.Errorf("import INI %q: %w", iniPath, err)
			}
			return writeConfigOutput(cmd, cfg, format, outPath)
		},
	}
	cmd.Flags().StringVar(&iniPath, "ini", "", "Path to legacy stream*.ini file")
	cmd.Flags().StringVar(&client, "client", "EXAMPLE", "Client name")
	cmd.Flags().StringVar(&stream, "stream", "STREAM01", "Stream name")
	cmd.Flags().StringVarP(&outPath, "out", "o", "", "Write converted config to file (default stdout; .yaml/.yml selects YAML automatically)")
	cmd.Flags().StringVar(&format, "format", "", "Output format: json or yaml (default: inferred from --out or json)")
	_ = cmd.MarkFlagRequired("ini")
	return cmd
}

func newConfigConvertCmd() *cobra.Command {
	var (
		inPath  string
		outPath string
		format  string
	)
	cmd := &cobra.Command{
		Use:   "convert",
		Short: "Convert a validated seki config between JSON and YAML formats",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load(inPath)
			if err != nil {
				return fmt.Errorf("load config %q: %w", inPath, err)
			}
			targetFmt := format
			if strings.TrimSpace(targetFmt) == "" && strings.TrimSpace(outPath) == "" {
				// Toggle format automatically when writing to stdout without --format.
				if config.IsYAMLPath(inPath) {
					targetFmt = formatJSON
				} else {
					targetFmt = formatYAML
				}
			}
			return writeConfigOutput(cmd, cfg, targetFmt, outPath)
		},
	}
	cmd.Flags().StringVarP(&inPath, "in", "i", defaultConfigFile, "Source JSON or YAML config path")
	cmd.Flags().StringVarP(&outPath, "out", "o", "", "Destination file (default stdout; .yaml/.yml selects YAML automatically)")
	cmd.Flags().StringVar(&format, "format", "", "Target format: json or yaml (default: inferred from --out or toggled from --in)")
	return cmd
}

// Command codarr runs the API, the SPA, the queue worker and the scan schedule in one process.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/pontiki-ab/gokit/v3/flagenv"
	"go.uber.org/zap"
)

// Bootstrap config is flags and environment only; everything else lives in SQLite (plan.md 21).
const (
	defaultDB       = "/data/codarr.db"
	defaultListen   = ":8080"
	defaultLogLevel = "info"
	defaultFfmpeg   = "ffmpeg"
	defaultFfprobe  = "ffprobe"
)

// version, commit and buildTime are stamped at build time with -ldflags.
var (
	version   = "dev"
	commit    = "unknown" //nolint:gochecknoglobals // set by -ldflags
	buildTime string      //nolint:gochecknoglobals // set by -ldflags
)

type config struct {
	db       string
	listen   string
	logLevel string
	ffmpeg   string
	ffprobe  string
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "codarr: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := parseFlags(os.Args[1:])
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	app, err := build(ctx, cfg)
	if err != nil {
		return err
	}

	defer app.close()

	app.logger.Info("starting codarr",
		zap.String("listen", cfg.listen),
		zap.String("db", cfg.db),
		zap.String("version", app.build.Version),
		zap.String("commit", app.build.Commit),
		zap.String("policy_hash", app.policyHash))

	if err := app.serve(ctx); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}

	return nil
}

// parseFlags reads the five bootstrap values of plan.md 21: CODARR_* variables,
// then the command line.
func parseFlags(args []string) (config, error) {
	var cfg config

	fs := flag.NewFlagSet("codarr", flag.ExitOnError)
	fs.StringVar(&cfg.db, "db", defaultDB, "path to the SQLite database")
	fs.StringVar(&cfg.listen, "listen", defaultListen, "address to listen on")
	fs.StringVar(&cfg.logLevel, "log-level", defaultLogLevel, "log level: debug, info, warn or error")
	fs.StringVar(&cfg.ffmpeg, "ffmpeg", defaultFfmpeg, "path to the ffmpeg binary")
	fs.StringVar(&cfg.ffprobe, "ffprobe", defaultFfprobe, "path to the ffprobe binary")

	if err := (flagenv.Env{Prefix: "CODARR_", Lookup: os.LookupEnv}).Parse(fs, args); err != nil {
		return config{}, fmt.Errorf("config: %w", err)
	}

	return cfg, nil
}

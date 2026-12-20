package main

import (
	"context"
	"fmt"
	"runtime"
	"runtime/debug"
	"time"

	"github.com/pontiki-ab/gokit/v3/jobmetrics"
	"github.com/yama6a/codarr/internal/api"
	"github.com/yama6a/codarr/internal/arr"
	"github.com/yama6a/codarr/internal/decide"
	"github.com/yama6a/codarr/internal/ffmpeg"
	"github.com/yama6a/codarr/internal/ffprobe"
	"github.com/yama6a/codarr/internal/hardware"
	"github.com/yama6a/codarr/internal/ingest"
	"github.com/yama6a/codarr/internal/job"
	"github.com/yama6a/codarr/internal/pkg/clock"
	"github.com/yama6a/codarr/internal/pkg/domain"
	"github.com/yama6a/codarr/internal/pkg/events"
	"github.com/yama6a/codarr/internal/pkg/fingerprint"
	"github.com/yama6a/codarr/internal/pkg/fsx"
	"github.com/yama6a/codarr/internal/pkg/metrics"
	"github.com/yama6a/codarr/internal/pkg/store"
	"github.com/yama6a/codarr/internal/plex"
	"github.com/yama6a/codarr/internal/promote"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// The schema ships no settings row and store holds no policy, so first-run
// defaults are stated here, once (plan.md 21).
var defaultSettings = domain.Settings{ //nolint:gochecknoglobals // first-run defaults, stated once
	TempDir:             "/tmp",
	QSVDevice:           "/dev/dri/renderD128",
	ScanEnabled:         true,
	ScanCron:            "0 4 * * *",
	ScanRateLimitFPS:    50,
	QueuePaused:         false,
	PrioritiseQuickJobs: true,
	FullHashEnabled:     false,
}

// app is everything constructed, held together only so shutdown can reach it.
type app struct {
	cfg        config
	logger     *zap.Logger
	db         *store.DB
	store      store.Store
	queue      *job.Service
	scheduler  *ingest.Scheduler
	pruner     *events.Pruner
	refresher  *metrics.Refresher
	metrics    *metrics.Metrics
	api        *api.Server
	build      api.Build
	policyHash string
	hardware   *hardware.Prober
}

func (a *app) close() {
	if a.db != nil {
		if err := a.db.Close(); err != nil {
			a.logger.Error("closing the database failed", zap.Error(err))
		}
	}

	// Syncing os.Stdout returns EINVAL on Linux, so the error is not worth reporting.
	_ = a.logger.Sync()
}

//nolint:funlen // pure wiring: one long list of constructors with no branching to hide
func build(ctx context.Context, cfg config) (*app, error) {
	level, err := zapcore.ParseLevel(cfg.logLevel)
	if err != nil {
		return nil, fmt.Errorf("log level: %w", err)
	}

	// The store needs a logger and the logger needs the store, so it is built
	// twice over the same pools.
	bootstrap := events.New(events.Options{Level: level})

	db, err := store.OpenAndMigrate(ctx, cfg.db, bootstrap)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}

	// The store behind the events core logs to the bootstrap logger, so an insert
	// that logs cannot recurse into another insert.
	logger := events.New(events.Options{
		Level: level,
		Store: store.New(db, bootstrap),
	})

	st := store.New(db, logger)

	clk := clock.System()

	defaults := defaultSettings
	defaults.UpdatedAt = clk.Now()

	if err := st.EnsureSettings(ctx, defaults); err != nil {
		return nil, fmt.Errorf("ensure settings: %w", err)
	}

	settings, err := st.GetSettings(ctx)
	if err != nil {
		return nil, fmt.Errorf("read settings: %w", err)
	}

	var (
		fs     = fsx.OS()
		fp     = fingerprint.New(fs)
		probe  = ffprobe.New(cfg.ffprobe)
		hw     = hardware.New(hardware.NewCLI(cfg.ffmpeg), st, fs, clk, settings.QSVDevice, settings.TempDir, logger)
		plexes = newPlexProvider(st, logger)
		arrs   = newArrProvider(st, logger)
		info   = buildInfo()
		mx     = metrics.New(info.Version, info.Commit)
	)

	// Both promote and job hold it: the worker notifies for a promotion that
	// completed during a crash (plan.md 19.2).
	notifier := arr.NewNotifier(plexes, arrs, logger)

	promoter := promote.New(promote.Deps{
		FS:            fs,
		Clock:         clk,
		Prober:        &prober{cli: probe},
		Guard:         plexes,
		Fingerprinter: fp,
		Notifier:      notifier,
		Copier:        promote.NewFSCopier(fs),
		Logger:        logger,
		TempDir:       settings.TempDir,
		Metrics:       mx,
	})

	ingestAnalyzer := ingest.NewAnalyzer(fs, fp, probe, st, clk, logger)
	scanner := ingest.NewScanner(fs, st, ingestAnalyzer, clk, logger)

	queue := job.New(job.Deps{
		Store:         st,
		Prober:        probe,
		Promoter:      promoter,
		FS:            fs,
		Fingerprinter: fp,
		Notifier:      notifier,
		Hardware:      hw,
		Analyzer:      &analyzer{inner: ingestAnalyzer, store: st},
		NewEncoder:    newEncoder(cfg.ffmpeg),
		Clock:         clk,
		Logger:        logger,
		Metrics:       mx,
		Version:       info.Version,
	})

	server := api.New(api.Deps{
		Store:         st,
		DB:            db.Reader(),
		Queue:         queue,
		Analyzer:      ingestAnalyzer,
		Scanner:       scanner,
		Webhooks:      ingest.NewWebhook(st, ingestAnalyzer, fs, logger),
		Hardware:      hw,
		Fingerprinter: fp,
		FS:            fs,
		PlexAuth:      mustPlexAuth(),
		PlexFactory:   plexes.APIClient,
		ArrFactory:    arrs.APIClient,
		Metrics:       mx,
		Clock:         clk,
		Logger:        logger,
		Build:         info,
		FfmpegVersion: ffmpegVersion(ctx, hw, logger),
	})

	return &app{
		cfg:       cfg,
		logger:    logger,
		db:        db,
		store:     st,
		queue:     queue,
		scheduler: ingest.NewScheduler(st, scanner, clk, logger, newJob(mx, "scheduled_scan")),
		pruner:    events.NewPruner(st, clk, logger, newJob(mx, "events_prune"), 0),
		refresher: metrics.NewRefresher(mx, st, clk, logger, newJob(mx, "metrics_refresh"), 0,
			plexProbe(plexes), arrProbe(st, arrs)),
		metrics:    mx,
		api:        server,
		build:      info,
		policyHash: decide.PolicyHash(),
		hardware:   hw,
	}, nil
}

func newJob(mx *metrics.Metrics, task string) *jobmetrics.Job {
	return jobmetrics.New(mx.Registry(), metrics.Namespace, task)
}

// newEncoder builds one runner per invocation because progress is a percentage
// against the probed duration of that file (plan.md 14.3).
func newEncoder(bin string) job.NewEncoder {
	return func(duration time.Duration) job.Encoder {
		return ffmpeg.NewRunner(bin, ffmpeg.DefaultGrace, duration)
	}
}

// ffmpegVersion is read once because the binary cannot change under a running process.
func ffmpegVersion(ctx context.Context, hw *hardware.Prober, logger *zap.Logger) string {
	version, err := hw.Version(ctx)
	if err != nil {
		logger.Warn("could not read the ffmpeg version", zap.Error(err))

		return ""
	}

	return version
}

// mustPlexAuth cannot fail: its only error is an unusable base URL, and that URL is a constant.
func mustPlexAuth() *plex.Auth {
	auth, err := plex.NewAuth(plex.AuthConfig{})
	if err != nil {
		panic(fmt.Sprintf("plex auth base url is not usable: %v", err))
	}

	return auth
}

// buildInfo prefers the values stamped by the image build. The VCS data of the Go
// toolchain and the module version only fill in for a binary built without them.
func buildInfo() api.Build {
	out := api.Build{Version: version, Commit: commit, GoVersion: runtime.Version()}
	out.BuiltAt, _ = time.Parse(time.RFC3339, buildTime)

	info, ok := debug.ReadBuildInfo()
	if !ok {
		return out
	}

	if out.Version == "dev" && info.Main.Version != "" && info.Main.Version != "(devel)" {
		out.Version = info.Main.Version
	}

	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			if out.Commit == "unknown" {
				out.Commit = s.Value
			}
		case "vcs.time":
			if out.BuiltAt.IsZero() {
				out.BuiltAt, _ = time.Parse(time.RFC3339, s.Value)
			}
		}
	}

	return out
}

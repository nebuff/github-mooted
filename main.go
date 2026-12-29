// Command githubwatch runs the GitHub Watch Mooted bot.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/nebuff/mooted-go"

	"github.com/nebuff/github-watch/internal/bot"
	"github.com/nebuff/github-watch/internal/config"
	"github.com/nebuff/github-watch/internal/github"
	"github.com/nebuff/github-watch/internal/store"
)

const userAgent = "github-watch/1.0"

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if err := run(logger); err != nil {
		logger.Error("GitHub Watch stopped with an error", "err", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	if err := config.LoadEnvFile(".env"); err != nil {
		return err
	}
	cfg, err := config.FromEnv()
	if err != nil {
		return err
	}
	var appAuth *github.AppAuth
	if cfg.GitHubApp != nil {
		appAuth, err = github.NewAppAuth(github.AppAuthOptions{
			ClientID:      cfg.GitHubApp.ClientID,
			AppID:         cfg.GitHubApp.AppID,
			PrivateKeyPEM: cfg.GitHubApp.PrivateKeyPEM,
		})
		if err != nil {
			return fmt.Errorf("GitHub App auth: %w", err)
		}
	}
	st, err := store.Open(cfg.DataDir)
	if err != nil {
		return err
	}

	api := mooted.New(cfg.MootedToken,
		mooted.WithBaseURL(cfg.MootedBaseURL),
		mooted.WithUserAgent(userAgent),
	)
	startCtx, cancelStart := context.WithTimeout(context.Background(), 45*time.Second)
	me, err := api.GetCurrentBot(startCtx)
	if err != nil {
		cancelStart()
		return fmt.Errorf("check bot token: %w", err)
	}
	if _, err := api.ReplaceCommands(startCtx, bot.Commands()); err != nil {
		cancelStart()
		return fmt.Errorf("register commands: %w", err)
	}
	cancelStart()

	gh := github.NewClient(github.Options{
		Token:              cfg.GitHubToken,
		App:                appAuth,
		UserAgent:          userAgent,
		MinRequestInterval: github.RecommendedRequestSpacing(cfg.HasGitHubAuth()),
	})
	watchBot := bot.New(api, st, gh, bot.Options{
		Logger:       logger,
		PollInterval: cfg.PollInterval,
	})
	githubAuth := "none"
	switch {
	case appAuth != nil:
		githubAuth = "app"
	case cfg.GitHubToken != "":
		githubAuth = "token"
	}
	logger.Info("starting GitHub Watch",
		"bot", me.Username,
		"poll_interval", cfg.PollInterval.String(),
		"github_auth", githubAuth,
	)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		watchBot.RunPoller(runCtx)
	}()

	gateway := api.Gateway()
	gateway.RetryUnauthorized = 30 * time.Second
	gatewayErr := gateway.Run(runCtx, watchBot.HandleGatewayEvent)
	cancelRun()
	wg.Wait()

	if ctx.Err() != nil {
		logger.Info("GitHub Watch stopped")
		return nil
	}
	if gatewayErr != nil && !errors.Is(gatewayErr, context.Canceled) {
		return fmt.Errorf("gateway: %w", gatewayErr)
	}
	return nil
}

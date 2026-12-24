/*
Copyright The Treebind Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Command bridge keeps an application that has its objects in a database, and a directory with a file for each of
// them, in step (docs/adr/0097).
//
// It runs beside the application, in a container with the image of the application when the driver needs something of
// that. The command install brings it there. The commands sync and take are for a person, in the container of the
// bridge that runs.
package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/treebind/treebind/internal/agent/umask"
	"github.com/treebind/treebind/internal/bridge"
	"github.com/treebind/treebind/internal/bridge/driver"
	"github.com/treebind/treebind/internal/bridge/service"
	"github.com/treebind/treebind/internal/bridge/settings"
)

// The exit codes.
const (
	exitOK = 0
	// exitFailed is also for objects that are not in step after sync and take.
	exitFailed = 1
	// exitConfig is for what a restart does not cure.
	exitConfig = 2
)

const usage = `treebind-bridge keeps an application and a directory in step.

  treebind-bridge run [--config <file>]
      Does so until it is stopped.
  treebind-bridge install <directory>
      Copies the program into the directory, with the drivers that it has.
  treebind-bridge sync [--config <file>]
      Has the bridge that runs here look now, and says what is not in step.
  treebind-bridge take [--config <file>] git|app <id>...
      Ends the conflict of these objects: the side that is named wins, and the version of the other one is written over.

The settings are in /etc/bridge/bridge.yaml when no file is named.
`

// stopTime is how long the answers may take after the last pass.
const stopTime = 5 * time.Second

func main() {
	// Another user of the group writes to the same directory.
	umask.Set()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// errUsage is for a command line that says nothing the program can do.
var errUsage = errors.New("usage")

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	err := dispatch(ctx, args, stdout, stderr)
	switch {
	case err == nil:
		return exitOK
	case errors.Is(err, errUsage):
		_, _ = io.WriteString(stderr, usage)
		return exitConfig
	case errors.Is(err, errOpen):
		// What is not in step was said.
		return exitFailed
	}
	_, _ = fmt.Fprintln(stderr, "treebind-bridge:", err)
	if errors.As(err, new(configError)) {
		return exitConfig
	}
	return exitFailed
}

// configError is one that a restart does not cure.
type configError struct{ error }

func dispatch(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errUsage
	}
	command, args := args[0], args[1:]
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	config := flags.String("config", "/etc/bridge/bridge.yaml", "")
	if flags.Parse(args) != nil {
		return errUsage
	}
	args = flags.Args()
	if command == "install" && len(args) == 1 {
		return install(args[0])
	}

	take := map[string]bridge.Winner{}
	switch {
	case (command == "run" || command == "sync") && len(args) == 0:
	case command == "take" && len(args) > 1 && (args[0] == "git" || args[0] == "app"):
		for _, id := range args[1:] {
			take[id] = map[string]bridge.Winner{"git": bridge.GitWins, "app": bridge.AppWins}[args[0]]
		}
	default:
		return errUsage
	}
	s, err := settings.Load(*config)
	if err != nil {
		return configError{err}
	}
	if command == "run" {
		return serve(ctx, s, slog.New(slog.NewTextHandler(stderr, nil)))
	}
	return ask(ctx, s, take, stdout)
}

// serve makes the passes and answers, until the context ends.
func serve(ctx context.Context, s settings.Settings, log *slog.Logger) error {
	if _, err := service.ReadToken(s.TokenFile); err != nil {
		return configError{fmt.Errorf("the token cannot be read: %w", err)}
	}
	app, err := driver.New(s.Driver, func(line string) { log.Info("the driver says", "line", line) })
	if err != nil {
		return configError{err}
	}
	registry := prometheus.NewRegistry()
	report := service.NewReport(registry, log)
	b, err := bridge.Open(bridge.Settings{
		Volume: s.Volume, Synced: s.Files, State: s.State, App: report.Timed(app), Canonical: s.Object.Of, Options: s.Options,
	})
	if errors.Is(err, bridge.ErrInUse) {
		return err
	} else if err != nil {
		return configError{err}
	}
	defer func() {
		if err := b.Close(); err != nil {
			log.Error("the volume cannot be given back", "error", err)
		}
	}()
	loop, err := bridge.NewLoop(b, s.Every, report.After)
	if err != nil {
		return configError{err}
	}
	listener, err := net.Listen("tcp", fmt.Sprintf(":%d", s.Port))
	if err != nil {
		return err
	}
	server := (&service.Server{Loop: loop, TokenFile: s.TokenFile, Metrics: registry, Log: log}).HTTP()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	served := make(chan error, 1)
	go func() {
		defer cancel()
		served <- server.Serve(listener)
	}()
	// A default is seen here by who did not write the setting.
	log.Info("the bridge starts", "volume", s.Volume, "files", s.Files, "port", s.Port, "every", s.Every,
		"onConflict", cmp.Or(s.Options.OnConflict, "report"), "removeObjects", s.Options.RemoveObjects)

	// It comes back when the pass that is under way has ended. Until then the endpoint says how that one is.
	loop.Run(ctx)
	stopping, done := context.WithTimeout(context.WithoutCancel(ctx), stopTime)
	defer done()
	err = server.Shutdown(stopping)
	if end := <-served; !errors.Is(end, http.ErrServerClosed) {
		return end
	}
	if err != nil {
		log.Warn("not everybody got an answer", "error", err)
	}
	log.Info("the bridge has stopped")
	return nil
}

// install copies the program into a directory, and the drivers that come with it.
func install(dir string) error {
	path, err := os.Executable()
	if err != nil {
		return err
	}
	program, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = program.Close() }()
	if err := put(dir, "treebind-bridge", program, 0o755); err != nil {
		return err
	}
	for _, app := range settings.Apps {
		if err := put(dir, app.File, bytes.NewReader(app.Script), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// put writes a file. It gets its name at the end, because the one from before may be in use.
func put(dir, name string, content io.Reader, mode os.FileMode) error {
	out, err := os.CreateTemp(dir, "."+name+"-")
	if err != nil {
		return err
	}
	_, err = io.Copy(out, content)
	if err = errors.Join(err, out.Chmod(mode), out.Close()); err == nil {
		err = os.Rename(out.Name(), filepath.Join(dir, name))
	}
	if err != nil {
		return errors.Join(err, os.Remove(out.Name()))
	}
	return nil
}

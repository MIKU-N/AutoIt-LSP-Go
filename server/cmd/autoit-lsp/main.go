package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/protocol"
	"github.com/MIKU-N/AutoIt-LSP-Go/server/internal/server"
)

// version is overridden at build time via `-ldflags="-X main.version=..."`.
var version = "0.1.0"

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	fs := flag.NewFlagSet("autoit-lsp", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)

	showVersion := fs.Bool("version", false, "Print version information and exit")
	logFilePath := fs.String("log-file", "", "Optional file path for server logs (defaults to stderr)")

	if err := fs.Parse(args); err != nil {
		return 2
	}

	if *showVersion {
		fmt.Printf("autoit-lsp %s\n", version)
		return 0
	}

	var logWriter io.Writer = os.Stderr
	var logFile *os.File
	if *logFilePath != "" {
		f, err := os.OpenFile(*logFilePath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			fmt.Fprintf(os.Stderr, "[autoit-lsp] warning: failed to open log file %q: %v (falling back to stderr)\n", *logFilePath, err)
		} else {
			logFile = f
			logWriter = f
		}
	}
	if logFile != nil {
		defer logFile.Close()
	}

	logger := log.New(logWriter, "[autoit-lsp] ", log.LstdFlags|log.Lmicroseconds)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv := server.New(server.Options{
		Version: version,
		Logger:  logger,
	})
	defer srv.Close()

	conn := protocol.NewConn(os.Stdin, os.Stdout, srv)
	srv.AttachConn(conn)

	if err := conn.Serve(ctx); err != nil {
		logger.Printf("ERROR transport error: %v", err)
		return 1
	}

	return srv.ExitCode()
}

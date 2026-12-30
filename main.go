package main

import (
	"bufio"
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/nefelibetas/GoImplens/internal/lsp"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer cancel()

	log.SetOutput(os.Stderr)
	r, w := bufio.NewReader(os.Stdin), os.Stdout

	srv := lsp.NewServer()
	go func() {
		srv.Handle(r, w)
		cancel()
	}()

	<-ctx.Done()
}

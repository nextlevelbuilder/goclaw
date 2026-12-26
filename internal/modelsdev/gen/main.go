// Command gen refreshes the embedded models.dev snapshot.
// Run it with: make models-snapshot
package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/nextlevelbuilder/goclaw/internal/modelsdev"
)

// minProviders guards against committing a truncated catalog.
const minProviders = 100

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: gen <output-file>")
		os.Exit(2)
	}
	if err := run(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, "models.dev snapshot:", err)
		os.Exit(1)
	}
}

func run(path string) error {
	client := &http.Client{Timeout: time.Minute}
	snapshot, err := modelsdev.Fetch(context.Background(), client, modelsdev.DefaultURL, "")
	if err != nil {
		return err
	}
	if n := len(snapshot.Providers); n < minProviders {
		return fmt.Errorf("only %d providers, want at least %d", n, minProviders)
	}
	var buf bytes.Buffer
	if err := modelsdev.EncodeSnapshot(&buf, snapshot); err != nil {
		return err
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		return err
	}
	fmt.Printf("wrote %d providers (%d bytes) to %s\n", len(snapshot.Providers), buf.Len(), path)
	return nil
}

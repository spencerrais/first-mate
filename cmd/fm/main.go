package main

import (
	"context"
	"fmt"
	"os"

	"github.com/spencerrais/first-mate/internal/cli"
)

func main() {
	app := cli.NewApp()
	if err := app.Run(context.Background(), os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "fm: %v\n", err)
		os.Exit(1)
	}
}

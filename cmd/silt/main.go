package main

import (
	"fmt"
	"os"

	"github.com/psuijkRTS/silt/internal/app"
)

func main() {
	if err := app.Run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

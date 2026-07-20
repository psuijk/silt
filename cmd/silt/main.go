// Command silt is the entrypoint for the silt app (CLI + serve).
//
// It stays thin: parse args, dispatch into internal packages, render the result.
// Commands (init, update, plan, status, list, serve) are wired in later M0 steps;
// this is the skeleton per docs/architecture.md §12.
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stdout, "silt: skeleton — no commands wired yet (M0)")
}

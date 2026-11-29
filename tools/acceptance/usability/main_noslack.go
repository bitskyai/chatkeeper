//go:build noslack

package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "acceptance driver requires the default plugin build")
	os.Exit(2)
}

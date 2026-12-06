// Command narwal runs OCI images as short-lived boxes: pull, run, ps, stop.
//
// This is the standalone binary of the narwal repository. The same code is
// embedded in the akmesh binary as `akmesh narwal`; there the call runs under
// akmesh's Landlock policy. Here there is no policy layer, so a set
// AKMESH_POLICY is refused instead of being silently ignored.
package main

import (
	"fmt"
	"os"

	"github.com/gurucoyote/narwal/internal/narwal"
)

func main() {
	if os.Getenv("AKMESH_POLICY") != "" {
		fmt.Fprintf(os.Stderr, "narwal: AKMESH_POLICY is set, but this standalone binary does not apply a Landlock policy\n")
		fmt.Fprintf(os.Stderr, "narwal: run narwal through the akmesh binary (akmesh narwal) when the policy has to hold\n")
		os.Exit(2)
	}
	os.Exit(narwal.Run("narwal", os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

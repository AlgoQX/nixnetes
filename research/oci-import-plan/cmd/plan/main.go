//go:build linux

// Read-only research CLI; not part of Nixnetes runtime and cannot stage or import.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	ociplan "github.com/AlgoQX/nixnetes/research/oci-import-plan"
)

func main() {
	var opt ociplan.Options
	var file string
	flag.StringVar(&file, "archive", "", "real absolute path to reviewed OCI tar")
	flag.StringVar(&opt.Name, "name", "", "local workload name")
	flag.StringVar(&opt.ArchiveSHA256, "archive-sha256", "", "independently reviewed archive SHA256")
	flag.StringVar(&opt.ManifestDigest, "manifest-digest", "", "independently reviewed image manifest SHA256 digest")
	flag.BoolVar(&opt.Reviewed, "confirm-reviewed-local-archive", false, "assert trusted operator-reviewed provenance (not cryptographic signature verification)")
	flag.Parse()
	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "unexpected positional arguments; no plan")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	p, err := ociplan.PlanReviewedArchive(ctx, file, opt)
	if err != nil {
		fmt.Fprintln(os.Stderr, "reviewed local OCI archive refused:", err)
		os.Exit(1)
	}
	if err = json.NewEncoder(os.Stdout).Encode(p); err != nil {
		os.Exit(1)
	}
}

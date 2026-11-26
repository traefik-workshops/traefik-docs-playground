// Command build prepares web/gen: the vendored browser dependencies, a Nix
// closure for each playground mode, and the playground files the guest runs.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

func main() {
	root := flag.String("root", ".", "the experiment's root directory")
	flag.Parse()

	if err := build(*root); err != nil {
		fmt.Fprintln(os.Stderr, "build:", err)
		os.Exit(1)
	}
}

func build(root string) error {
	cache := filepath.Join(root, ".cache")
	gen := filepath.Join(root, "web", "gen")
	if err := os.RemoveAll(gen); err != nil {
		return err
	}

	for _, pkg := range npmPackages {
		if err := vendor(cache, filepath.Join(gen, "vendor"), pkg); err != nil {
			return fmt.Errorf("vendoring %s: %w", pkg.name, err)
		}
	}

	names := make([]string, 0, len(modes))
	for name := range modes {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		c, err := resolveClosure(cache, modes[name])
		if err != nil {
			return fmt.Errorf("%s closure: %w", name, err)
		}
		if err := writeJSON(filepath.Join(gen, "closure-"+name+".json"), c); err != nil {
			return err
		}
		var total int64
		for _, p := range c.Paths {
			total += p.FileSize
		}
		fmt.Fprintf(os.Stderr, "%s: %d store paths, %.1f MB to download\n", name, len(c.Paths), float64(total)/1e6)
	}

	if err := buildPlayground(root, cache, filepath.Join(gen, "playground"), names); err != nil {
		return err
	}
	images, err := buildImages(cache, filepath.Join(gen, "images"))
	if err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(gen, "images.json"), images); err != nil {
		return err
	}

	examples, err := readExamples(filepath.Join(root, "playground", "examples"), names)
	if err != nil {
		return err
	}
	return writeJSON(filepath.Join(gen, "examples.json"), examples)
}

func writeJSON(name string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(name, append(data, '\n'))
}

func writeFile(name string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return err
	}
	return os.WriteFile(name, data, 0o644)
}

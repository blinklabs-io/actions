// Copyright 2026 Blink Labs Software

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type chartRegistry struct{ fakeRegistry }

func (chartRegistry) DefaultImageOnly(p pin) (bool, error) {
	return new(registry).DefaultImageOnly(p)
}

func TestDefaultImageOnlyChartWithOverride(t *testing.T) {
	root := fixture(t)
	file := filepath.Join(root, helmfilePath)
	write(t, file, read(t, file)+"  - name: second\n    chart: charts/local\n    values:\n      - service/values.yaml\n")
	bin := t.TempDir()
	helm := filepath.Join(bin, "helm")
	write(t, helm, `#!/bin/sh
set -eu
case "$1" in
  pull)
    folder="$7/service"
    mkdir -p "$folder/templates"
    printf 'name: service\nversion: %s\nappVersion: %s\n' "$4" "$4" > "$folder/Chart.yaml"
    printf 'image:\n  tag: "%s"\n' "$4" > "$folder/values.yaml"
    printf '%s\n' "${CHANGE:+$4}" > "$folder/templates/service.yaml"
    ;;
  *) exit 1 ;;
esac
`)
	if err := os.Chmod(helm, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CHANGE", "")
	r := chartRegistry{testRegistry()}
	planned, skipped, err := plan(root, r)
	if err != nil || len(planned["service"]) != 0 || !strings.Contains(strings.Join(skipped, " "), "overridden image.tag") {
		t.Fatalf("ineffective chart proposed: planned=%v skipped=%v err=%v", planned, skipped, err)
	}
	t.Setenv("CHANGE", "template")
	planned, _, err = plan(root, r)
	if err != nil || len(planned["service"]) != 1 {
		t.Fatalf("template change missing: planned=%v err=%v", planned, err)
	}
	t.Setenv("CHANGE", "")
	write(t, file, strings.Split(read(t, file), "  - name: second")[0])
	planned, _, err = plan(root, r)
	if err != nil || len(planned["service"]) != 2 {
		t.Fatalf("paired upgrade missing: planned=%v err=%v", planned, err)
	}
}

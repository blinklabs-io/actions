// Copyright 2026 Blink Labs Software

package main

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

type chartContent struct {
	files map[string][sha256.Size]byte
	tag   string
}

func (r *registry) chartContent(source, version string) (chartContent, error) {
	key := source + ":" + version
	if c, ok := r.charts[key]; ok {
		return c, nil
	}
	dir, err := os.MkdirTemp("", "pin-chart-")
	if err != nil {
		return chartContent{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if _, err := command("", "helm", "pull", source, "--version", version, "--untar", "--untardir", dir); err != nil {
		return chartContent{}, err
	}
	c := chartContent{files: make(map[string][sha256.Size]byte)}
	tree := os.DirFS(filepath.Join(dir, filepath.Base(source)))
	err = fs.WalkDir(tree, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("unexpected file in chart: %s", name)
		}
		data, err := fs.ReadFile(tree, name)
		if err != nil {
			return err
		}
		if name == "Chart.yaml" || name == "values.yaml" {
			var fields map[string]any
			if err := yaml.Unmarshal(data, &fields); err != nil {
				return err
			}
			if name == "Chart.yaml" {
				delete(fields, "version")
				delete(fields, "appVersion")
			} else if image, ok := fields["image"].(map[string]any); ok {
				c.tag, _ = image["tag"].(string)
				delete(image, "tag")
			}
			data, err = yaml.Marshal(fields)
			if err != nil {
				return err
			}
		}
		c.files[name] = sha256.Sum256(data)
		return nil
	})
	if err != nil {
		return chartContent{}, err
	}
	if r.charts == nil {
		r.charts = make(map[string]chartContent)
	}
	r.charts[key] = c
	return c, nil
}

func (r *registry) DefaultImageOnly(p pin) (bool, error) {
	old, err := r.chartContent(p.Source, p.Current)
	if err != nil {
		return false, err
	}
	next, err := r.chartContent(p.Source, p.Target)
	if err != nil {
		return false, err
	}
	return old.tag != "" && next.tag != "" && old.tag != next.tag && maps.Equal(old.files, next.files), nil
}

// A shared values file can override a chart default even though this release
// cannot update that file. The last primary image tag wins across layers.
func retainedImageTag(root string, spec releaseSpec, pins []pin) (string, error) {
	var tag string
	for _, path := range valuePaths(spec) {
		if filepath.Base(path) == "secrets.yaml" {
			continue
		}
		fields, err := yamlFields(filepath.Join(root, path))
		if err != nil {
			return "", err
		}
		for _, f := range fields {
			if f.Parents != "image" || f.Key != "tag" {
				continue
			}
			tag = f.Value
			for _, p := range pins {
				if p.Kind != "image" || p.Path != path {
					continue
				}
				entries, err := imageEntries(root, path)
				if err != nil {
					return "", err
				}
				if p.Ordinal < len(entries) && entries[p.Ordinal].Line == f.Line && p.Target != tag {
					tag = ""
				}
			}
		}
	}
	return tag, nil
}

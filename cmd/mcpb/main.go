// Command mcpb packages one release binary for local MCP clients.
package main

import (
	"archive/zip"
	"debug/buildinfo"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
)

var releaseVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:[-+][0-9A-Za-z.+-]+)?$`)

func main() {
	binary := flag.String("binary", "", "path to a GoReleaser mcp-whatsapp executable")
	version := flag.String("version", "", "release or snapshot version")
	output := flag.String("output", "dist", "directory for the resulting MCPB archive")
	flag.Parse()
	if err := pack(*binary, *version, *output); err != nil {
		log.Fatal(err)
	}
}

func pack(binary, version, output string) error {
	if !releaseVersion.MatchString(version) {
		return fmt.Errorf("invalid bundle version")
	}
	build, err := buildinfo.ReadFile(binary)
	if err != nil {
		return err
	}
	settings := make(map[string]string, len(build.Settings))
	for _, entry := range build.Settings {
		settings[entry.Key] = entry.Value
	}
	goos, arch := settings["GOOS"], settings["GOARCH"]
	platform := map[string]string{"darwin": "darwin", "linux": "linux", "windows": "win32"}[goos]
	if build.Path != "mcp-whatsapp" || platform == "" || (arch != "amd64" && arch != "arm64") || settings["CGO_ENABLED"] != "0" {
		return fmt.Errorf("expected a supported CGO-free mcp-whatsapp release binary")
	}
	entry := "server/mcp-whatsapp"
	if goos == "windows" {
		entry += ".exe"
	}
	manifest := map[string]any{
		"manifest_version": "0.3", "name": "mcp-whatsapp", "version": version,
		"description": "Local WhatsApp MCP server over stdio", "author": map[string]string{"name": "algonacci"},
		"compatibility": map[string]any{"platforms": []string{platform}},
		"server":        map[string]any{"type": "binary", "entry_point": entry, "mcp_config": map[string]any{"command": "${__dirname}/" + entry, "args": []string{}}},
	}
	if err := os.MkdirAll(output, 0755); err != nil {
		return err
	}
	f, err := os.CreateTemp(output, ".mcpb-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	archive := zip.NewWriter(f)
	writeErr := writeBundle(archive, manifest, entry, binary)
	zipErr, fileErr := archive.Close(), f.Close()
	for _, err := range []error{writeErr, zipErr, fileErr} {
		if err != nil {
			return err
		}
	}
	return os.Rename(f.Name(), filepath.Join(output, fmt.Sprintf("mcp-whatsapp_%s_%s_%s.mcpb", version, goos, arch)))
}

func writeBundle(archive *zip.Writer, manifest any, entry, binary string) error {
	out, err := archive.Create("manifest.json")
	if err != nil {
		return err
	}
	if err := json.NewEncoder(out).Encode(manifest); err != nil {
		return err
	}
	for _, file := range []struct {
		name, path string
		mode       os.FileMode
	}{{entry, binary, 0755}, {"LICENSE", "LICENSE", 0644}} {
		header := &zip.FileHeader{Name: file.name, Method: zip.Deflate}
		header.SetMode(file.mode)
		entry, err := archive.CreateHeader(header)
		if err != nil {
			return err
		}
		src, err := os.Open(file.path)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(entry, src)
		closeErr := src.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

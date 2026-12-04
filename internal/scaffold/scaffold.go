// Package scaffold holds the starter files that `kb init` writes into a new wiki.
package scaffold

import (
	"embed"
	"encoding/json"

	"github.com/spachava753/kb-cli/internal/config"
)

//go:embed templates/README.md templates/AGENTS.md
var templates embed.FS

// File is one starter file.
type File struct {
	Path string
	Data []byte
}

// Files returns the starter files for a new wiki: README.md, AGENTS.md, and a
// .kb.json that spells out the default rules so they are easy to edit.
func Files() ([]File, error) {
	var files []File
	for _, name := range []string{"README.md", "AGENTS.md"} {
		data, err := templates.ReadFile("templates/" + name)
		if err != nil {
			return nil, err
		}
		files = append(files, File{Path: name, Data: data})
	}
	cfg, err := json.MarshalIndent(config.DefaultWiki(), "", "  ")
	if err != nil {
		return nil, err
	}
	files = append(files, File{Path: config.FileName, Data: append(cfg, '\n')})
	return files, nil
}

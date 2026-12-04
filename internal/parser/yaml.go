package parser

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"usdm-preview/internal/model"
)

// Result holds the parsed USDM document, computed statistics, validation warnings,
// and safe local image paths referenced by the document.
type Result struct {
	Document    *model.Document
	Stats       model.Stats
	Warnings    []Warning
	LocalImages []string
}

// ParseBytes parses raw YAML bytes into a USDM Document with deterministic auto-numbered IDs
// and runs domain/asset validation against baseDir.
func ParseBytes(data []byte, baseDir string, scheme model.IDScheme) (*Result, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, fmt.Errorf("YAML内容が空です")
	}

	var root yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&root); err != nil {
		return nil, fmt.Errorf("YAML構文エラー: %w", err)
	}

	// Ensure there isn't a second unexpected YAML document with syntax errors.
	var extra yaml.Node
	if err := dec.Decode(&extra); err == nil {
		return nil, fmt.Errorf("YAML構文エラー: 複数ドキュメント（---）には対応していません")
	}

	if root.Kind != yaml.DocumentNode || len(root.Content) == 0 {
		return nil, fmt.Errorf("YAML構文エラー: ルートノードが空です")
	}
	if root.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("YAML型エラー: ルート要素はマップ（オブジェクト）である必要があります")
	}

	idWarnings := collectExplicitIDWarnings(&root)

	var doc model.Document
	if err := root.Decode(&doc); err != nil {
		return nil, fmt.Errorf("YAMLスキーマエラー: %w", err)
	}

	stats := model.AssignIDs(&doc, scheme)
	warnings, localImages := ValidateDocument(&doc, baseDir)
	warnings = append(idWarnings, warnings...)

	return &Result{
		Document:    &doc,
		Stats:       stats,
		Warnings:    warnings,
		LocalImages: localImages,
	}, nil
}

// ParseFile reads and parses a USDM YAML file from disk.
func ParseFile(path string, scheme model.IDScheme) (*Result, error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("パス解決エラー: %w", err)
	}
	data, err := os.ReadFile(absPath)
	if err != nil {
		return nil, fmt.Errorf("ファイル読み込みエラー (%s): %w", absPath, err)
	}
	return ParseBytes(data, filepath.Dir(absPath), scheme)
}

// collectExplicitIDWarnings walks the YAML AST and records warnings whenever an
// explicit "id" key is present, since IDs are auto-numbered deterministically.
func collectExplicitIDWarnings(node *yaml.Node) []Warning {
	var warnings []Warning
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		if n == nil {
			return
		}
		if n.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(n.Content); i += 2 {
				k := n.Content[i]
				v := n.Content[i+1]
				if k.Kind == yaml.ScalarNode && strings.EqualFold(strings.TrimSpace(k.Value), "id") {
					warnings = append(warnings, Warning{
						Code:    "EXPLICIT_ID_IGNORED",
						Target:  fmt.Sprintf("line %d", k.Line),
						Message: fmt.Sprintf("YAML内の id キー（%q）は無視され、自動採番 ID が使用されます", v.Value),
					})
				}
				walk(v)
			}
			return
		}
		for _, child := range n.Content {
			walk(child)
		}
	}
	walk(node)
	return warnings
}

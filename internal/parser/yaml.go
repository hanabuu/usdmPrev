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

// Result はパース済み USDM ドキュメント、集計値、警告一覧、および監視対象のローカル画像パスを保持する。
type Result struct {
	Document    *model.Document
	Stats       model.Stats
	Warnings    []Warning
	LocalImages []string
}

// ParseBytes は生の YAML バイト列をパースして決定論的 ID を採番し、
// baseDir を基準にドメイン制約と参照画像の検証を行う。
//
// 引数:
//   - data: 入力となる YAML ファイルのバイト列
//   - baseDir: 相対画像パスを解決する基準ディレクトリ（空文字時は存在確認をスキップ）
//   - scheme: ID 自動採番フォーマット設定
//
// 戻り値:
//   - *Result: パース・採番・検証の結果
//   - error: 空ファイル、YAML 構文エラー、複数ドキュメント、型不一致などの致命的エラー
func ParseBytes(data []byte, baseDir string, scheme model.IDScheme) (*Result, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, fmt.Errorf("YAML内容が空です")
	}

	var root yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&root); err != nil {
		return nil, fmt.Errorf("YAML構文エラー: %w", err)
	}

	// 2つ目以降の YAML ドキュメント（--- 区切り）が含まれている場合はエラーにする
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

	// 自動採番仕様に反する YAML 内 "id" キーの記載を AST から先行検出して警告化する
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

// ParseFile はディスク上の USDM YAML ファイルを読み込み、ParseBytes でパース・検証する。
//
// 引数:
//   - path: 読み込む YAML ファイルのパス
//   - scheme: ID 自動採番フォーマット設定
//
// 戻り値:
//   - *Result: パース・採番・検証の結果
//   - error: パス解決エラー、ファイル読み込みエラー、または YAML 解析エラー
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

// collectExplicitIDWarnings は YAML AST を再帰走査し、明示的な "id" キーが存在する箇所を
// 行番号付きで警告として収集する。
//
// 引数:
//   - node: 走査対象の YAML ルートノード
//
// 戻り値:
//   - []Warning: 検出された EXPLICIT_ID_IGNORED 警告のスライス
func collectExplicitIDWarnings(node *yaml.Node) []Warning {
	var warnings []Warning
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		if n == nil {
			return
		}
		if n.Kind == yaml.MappingNode {
			// MappingNode.Content は [key0, val0, key1, val1, ...] のペアで格納されている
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

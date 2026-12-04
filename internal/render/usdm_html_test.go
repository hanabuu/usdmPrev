package render_test

import (
	"strings"
	"testing"

	"usdm-preview/internal/model"
	"usdm-preview/internal/parser"
	"usdm-preview/internal/render"
)

func TestRenderHTML_StructureImagesAndEscaping(t *testing.T) {
	yamlSrc := `
category: "<script>alert(1)</script>認証"
groups:
  - name: "ログイン"
    requirements:
      - statement: "ログインできる"
        reason: "認証が必要"
        description: "補足メモ"
        split_by: "構成"
        children:
          - split_by: "状態"
            statement: "ロックする"
            reason: "安全性のため"
            spec_groups:
              - name: "ロック仕様"
                specs:
                  - prefix: "□□□"
                    statement: "5回失敗でロック"
                    images:
                      - path: "./assets/flow.png"
                        caption: "フロー図"
                        width: "360px"
                      - path: "https://example.com/diagram.svg"
                        alt: "外部図"
                        width: "100%; background:url(x)"
                      - path: "../secret.png"
`

	res, err := parser.ParseBytes([]byte(yamlSrc), "/tmp/work", model.DefaultIDScheme())
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}

	htmlOut, err := render.RenderHTML(res.Document, render.Options{
		BaseDir:      "/tmp/work",
		AssetVersion: 42,
	})
	if err != nil {
		t.Fatalf("render failed: %v", err)
	}

	if strings.Contains(htmlOut, "<script>alert(1)</script>") {
		t.Fatalf("expected raw script tag to be escaped")
	}

	mustContain := []string{
		"REQ-001",
		"REQ-001-1",
		"SPEC-001",
		"□□□",
		`/assets?path=assets%2Fflow.png&amp;v=42`,
		`alt="フロー図"`,
		`width: 360px; max-width: 100%;`,
		`https://example.com/diagram.svg`,
		`alt="外部図"`,
		`画像パスエラー`,
	}
	for _, want := range mustContain {
		if !strings.Contains(htmlOut, want) {
			t.Errorf("expected rendered HTML to contain %q\nHTML:\n%s", want, htmlOut)
		}
	}

	if strings.Contains(htmlOut, "background:url") {
		t.Errorf("invalid CSS width injection should have been stripped")
	}
}

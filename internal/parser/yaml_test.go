package parser_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"usdm-preview/internal/model"
	"usdm-preview/internal/parser"
)

func TestParseBytes_DeterministicAutoNumbering(t *testing.T) {
	yamlSrc := `
category: テストカテゴリ
groups:
  - name: グループA
    requirements:
      - statement: "要求1"
        reason: "理由1"
        children:
          - split_by: 構成
            statement: "分割要求1-1"
            reason: "理由1-1"
            children:
              - split_by: 状態
                statement: "分割要求1-1-1"
                reason: "理由1-1-1"
                spec_groups:
                  - name: 仕様G1
                    specs:
                      - prefix: "□□□"
                        statement: "仕様1"
                      - statement: "仕様2"
          - split_by: 時系列
            statement: "分割要求1-2"
            reason: "理由1-2"
            spec_groups:
              - name: 仕様G2
                specs:
                  - statement: "仕様3"
  - name: グループB
    requirements:
      - statement: "要求2"
        reason: "理由2"
        spec_groups:
          - name: 仕様G3
            specs:
              - statement: "仕様4"
`

	res1, err := parser.ParseBytes([]byte(yamlSrc), "", model.DefaultIDScheme())
	if err != nil {
		t.Fatalf("unexpected parse error: %v", err)
	}
	res2, err := parser.ParseBytes([]byte(yamlSrc), "", model.DefaultIDScheme())
	if err != nil {
		t.Fatalf("unexpected parse error on second parse: %v", err)
	}

	r1 := res1.Document.Groups[0].Requirements[0]
	if r1.ID != "REQ-001" {
		t.Fatalf("expected REQ-001, got %s", r1.ID)
	}
	if r1.Children[0].ID != "REQ-001-1" {
		t.Fatalf("expected REQ-001-1, got %s", r1.Children[0].ID)
	}
	if r1.Children[0].Children[0].ID != "REQ-001-1-1" {
		t.Fatalf("expected REQ-001-1-1, got %s", r1.Children[0].Children[0].ID)
	}
	if r1.Children[1].ID != "REQ-001-2" {
		t.Fatalf("expected REQ-001-2, got %s", r1.Children[1].ID)
	}
	r2 := res1.Document.Groups[1].Requirements[0]
	if r2.ID != "REQ-002" {
		t.Fatalf("expected REQ-002, got %s", r2.ID)
	}

	s1 := r1.Children[0].Children[0].SpecGroups[0].Specs[0].ID
	s2 := r1.Children[0].Children[0].SpecGroups[0].Specs[1].ID
	s3 := r1.Children[1].SpecGroups[0].Specs[0].ID
	s4 := r2.SpecGroups[0].Specs[0].ID
	if s1 != "SPEC-001" || s2 != "SPEC-002" || s3 != "SPEC-003" || s4 != "SPEC-004" {
		t.Fatalf("unexpected spec IDs: %s, %s, %s, %s", s1, s2, s3, s4)
	}

	if res2.Document.Groups[1].Requirements[0].SpecGroups[0].Specs[0].ID != s4 {
		t.Fatalf("expected deterministic ID %s across parses", s4)
	}
	if res1.Stats.RequirementCount != 5 || res1.Stats.SpecCount != 4 {
		t.Fatalf("unexpected stats: %+v", res1.Stats)
	}
}

func TestParseBytes_WarningsAndExplicitIDIgnored(t *testing.T) {
	tmpDir := t.TempDir()
	assetsDir := filepath.Join(tmpDir, "assets")
	if err := os.MkdirAll(assetsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	existingImg := filepath.Join(assetsDir, "ok.png")
	if err := os.WriteFile(existingImg, []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}

	yamlSrc := `
category: 警告テスト
groups:
  - name: G1
    requirements:
      - id: CUSTOM-999
        statement: "理由なし・不正画像テスト"
        spec_groups:
          - name: SG1
            specs:
              - id: SP-999
                statement: "画像テスト"
                images:
                  - path: "./assets/ok.png"
                    width: "360px"
                  - path: "./assets/missing.png"
                    width: "360px; color: red"
                  - path: "../outside.png"
                  - path: "./assets/bad.txt"
`

	res, err := parser.ParseBytes([]byte(yamlSrc), tmpDir, model.DefaultIDScheme())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	req := res.Document.Groups[0].Requirements[0]
	if req.ID != "REQ-001" {
		t.Fatalf("expected explicit id to be ignored and replaced with REQ-001, got %s", req.ID)
	}
	if req.SpecGroups[0].Specs[0].ID != "SPEC-001" {
		t.Fatalf("expected SPEC-001, got %s", req.SpecGroups[0].Specs[0].ID)
	}

	codes := map[string]bool{}
	for _, w := range res.Warnings {
		codes[w.Code] = true
	}

	expectedCodes := []string{
		"EXPLICIT_ID_IGNORED",
		"MISSING_REASON",
		"IMAGE_NOT_FOUND",
		"INVALID_IMAGE_WIDTH",
		"INVALID_IMAGE_PATH",
	}
	for _, code := range expectedCodes {
		if !codes[code] {
			t.Errorf("expected warning code %s in %+v", code, res.Warnings)
		}
	}

	if len(res.LocalImages) != 2 {
		t.Fatalf("expected 2 safe local image paths (ok.png and missing.png), got %v", res.LocalImages)
	}
}

func TestParseBytes_SyntaxAndTypeErrors(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{"empty", "   \n"},
		{"bad_yaml", "category: [unclosed"},
		{"non_map_root", "- item1\n- item2\n"},
		{"type_mismatch", "groups: not-a-list\n"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parser.ParseBytes([]byte(tc.src), "", model.DefaultIDScheme()); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}

func TestResolveLocalImagePath_Security(t *testing.T) {
	base := t.TempDir()
	outside := filepath.Join(filepath.Dir(base), "outside.png")
	_ = os.WriteFile(outside, []byte("x"), 0o644)

	linkPath := filepath.Join(base, "link.png")
	_ = os.Symlink(outside, linkPath)

	badPaths := []string{
		"",
		"../outside.png",
		"assets/../../outside.png",
		"/etc/passwd.png",
		"script.js",
		"link.png",
	}
	for _, p := range badPaths {
		if _, _, err := parser.ResolveLocalImagePath(base, p); err == nil {
			t.Errorf("expected security error for %q", p)
		}
	}

	abs, rel, err := parser.ResolveLocalImagePath(base, "./assets/diagram.PNG")
	if err != nil {
		t.Fatalf("unexpected error for valid relative path: %v", err)
	}
	if !strings.HasSuffix(abs, filepath.Join("assets", "diagram.PNG")) {
		t.Errorf("unexpected abs path: %s", abs)
	}
	if rel != "assets/diagram.PNG" {
		t.Errorf("unexpected normalized rel path: %s", rel)
	}
}

package parser

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"usdm-preview/internal/model"
)

// Warning はプレビュー表示を継続できる非致命的なドメイン警告・画像検証警告を表す。
type Warning struct {
	Code    string `json:"code"`
	Target  string `json:"target"`
	Message string `json:"message"`
}

// 配信・参照を許可する画像拡張子と対応する Content-Type のホワイトリスト
var allowedImageExts = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".gif":  "image/gif",
	".webp": "image/webp",
	".svg":  "image/svg+xml",
}

// CSS インジェクションを防ぐため width 指定に許可する安全なトークン形式
var cssWidthRe = regexp.MustCompile(`^(auto|\d+(\.\d+)?(px|%|em|rem|vw|vh))$`)

// AllowedImageContentType はファイルパスの拡張子が許可された画像種別かを判定し、
// 対応する MIME Content-Type を返す。
//
// 引数:
//   - path: 拡張子を判定するファイルパス
//
// 戻り値:
//   - string: 対応する MIME Content-Type（許可外の場合は空文字）
//   - bool: 許可された画像拡張子である場合 true
func AllowedImageContentType(path string) (string, bool) {
	ext := strings.ToLower(filepath.Ext(path))
	ct, ok := allowedImageExts[ext]
	return ct, ok
}

// IsRemoteImageURL は指定パスが HTTP または HTTPS の外部 URL かどうかを判定する。
//
// 引数:
//   - path: 画像の path 値
//
// 戻り値:
//   - bool: http:// または https:// で始まる場合 true
func IsRemoteImageURL(path string) bool {
	lower := strings.ToLower(strings.TrimSpace(path))
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}

// IsValidCSSWidth は画像の width 指定が空または安全な CSS 幅トークンであるかを検証する。
//
// 引数:
//   - width: YAML に記載された width 文字列
//
// 戻り値:
//   - bool: 空文字または許可パターン（auto / 数値+単位）に一致する場合 true
func IsValidCSSWidth(width string) bool {
	trimmed := strings.TrimSpace(width)
	if trimmed == "" {
		return true
	}
	return cssWidthRe.MatchString(trimmed)
}

// ResolveLocalImagePath は relPath がパストラバーサル（..）、絶対パス、基準外シンボリックリンク、
// 未許可拡張子を含まず baseDir 配下に安全に収まることを検証する。
//
// 引数:
//   - baseDir: 基準ディレクトリ（対象 YAML ファイルの親ディレクトリ。空文字時はパス形式と拡張子のみ検証）
//   - relPath: YAML または HTTP クエリから渡された相対画像パス
//
// 戻り値:
//   - string: 検証済みの絶対パス（baseDir が空の場合は正規化済み相対パス）
//   - string: スラッシュ区切りに正規化された相対パス
//   - error: セキュリティ違反・不正パス・未許可拡張子の場合のエラー
func ResolveLocalImagePath(baseDir, relPath string) (string, string, error) {
	trimmed := strings.TrimSpace(relPath)
	if trimmed == "" {
		return "", "", errors.New("画像パスが空です")
	}
	if strings.ContainsRune(trimmed, '\x00') {
		return "", "", errors.New("不正な画像パスです")
	}
	if filepath.IsAbs(trimmed) || strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, `\`) {
		return "", "", fmt.Errorf("絶対パスは使用できません: %s", trimmed)
	}

	cleaned := filepath.Clean(filepath.FromSlash(trimmed))
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("基準ディレクトリ外へのパス参照は禁止されています: %s", trimmed)
	}

	if _, ok := AllowedImageContentType(cleaned); !ok {
		return "", "", fmt.Errorf("許可されていない画像拡張子です (%s): %s", filepath.Ext(cleaned), trimmed)
	}

	if baseDir == "" {
		return cleaned, filepath.ToSlash(cleaned), nil
	}

	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return "", "", fmt.Errorf("基準ディレクトリの解決に失敗しました: %w", err)
	}
	absTarget := filepath.Join(absBase, cleaned)

	// Clean 後の絶対パス同士の相対関係を確認し、基準ディレクトリ外への逸脱を遮断する
	relCheck, err := filepath.Rel(absBase, absTarget)
	if err != nil || relCheck == "." || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("基準ディレクトリ外へのパス参照は禁止されています: %s", trimmed)
	}

	// 基準ディレクトリと対象ファイルがディスク上に存在する場合はシンボリックリンク解決後も境界内か確認する
	evalBase, baseErr := filepath.EvalSymlinks(absBase)
	if baseErr == nil {
		if evalTarget, targetErr := filepath.EvalSymlinks(absTarget); targetErr == nil {
			evalRel, relErr := filepath.Rel(evalBase, evalTarget)
			if relErr != nil || evalRel == "." || evalRel == ".." || strings.HasPrefix(evalRel, ".."+string(filepath.Separator)) {
				return "", "", fmt.Errorf("シンボリックリンクが基準ディレクトリ外を指しています: %s", trimmed)
			}
			absTarget = evalTarget
		}
	}

	return absTarget, filepath.ToSlash(relCheck), nil
}

// ValidateDocument は ID 採番済みの USDM ドキュメントに対して必須項目の欠落や
// ローカル画像の存在・安全性を検証し、警告一覧と監視対象のローカル画像パスを返す。
//
// 引数:
//   - doc: 検証対象の USDM ドキュメント
//   - baseDir: 相対画像パスを解決する基準ディレクトリ（空文字時はファイル存在確認をスキップ）
//
// 戻り値:
//   - []Warning: 検出された非致命的警告のスライス
//   - []string: 重複排除された安全なローカル画像絶対パスのスライス
func ValidateDocument(doc *model.Document, baseDir string) ([]Warning, []string) {
	if doc == nil {
		return []Warning{{
			Code:    "EMPTY_DOCUMENT",
			Target:  "document",
			Message: "USDM ドキュメントが空です",
		}}, nil
	}

	var warnings []Warning
	imageSet := make(map[string]struct{})
	var localImages []string

	if strings.TrimSpace(doc.Category) == "" {
		warnings = append(warnings, Warning{
			Code:    "MISSING_CATEGORY",
			Target:  "category",
			Message: "category（カテゴリ名）が未記載です",
		})
	}
	if len(doc.Groups) == 0 {
		warnings = append(warnings, Warning{
			Code:    "EMPTY_GROUPS",
			Target:  "groups",
			Message: "groups（要求グループ）が1件も定義されていません",
		})
	}

	// 要求ツリーを再帰的に検証するローカルクロージャ
	var validateReq func(req model.Requirement)
	validateReq = func(req model.Requirement) {
		if strings.TrimSpace(req.Statement) == "" {
			warnings = append(warnings, Warning{
				Code:    "MISSING_REQ_STATEMENT",
				Target:  req.ID,
				Message: "要求の statement（実現したいこと）が未記載です",
			})
		}
		if strings.TrimSpace(req.Reason) == "" {
			warnings = append(warnings, Warning{
				Code:    "MISSING_REASON",
				Target:  req.ID,
				Message: "要求の reason（理由）が未記載です（USDM では要求と理由のセット記載が推奨されます）",
			})
		}
		if len(req.Children) == 0 && len(req.SpecGroups) == 0 {
			warnings = append(warnings, Warning{
				Code:    "NO_SPECS_OR_CHILDREN",
				Target:  req.ID,
				Message: "分割要求（children）も仕様グループ（spec_groups）も定義されていません",
			})
		}

		for sgIdx, sg := range req.SpecGroups {
			if strings.TrimSpace(sg.Name) == "" {
				warnings = append(warnings, Warning{
					Code:    "MISSING_SPEC_GROUP_NAME",
					Target:  fmt.Sprintf("%s / spec_group[%d]", req.ID, sgIdx+1),
					Message: "仕様グループ名（name）が未記載です",
				})
			}
			if len(sg.Specs) == 0 {
				warnings = append(warnings, Warning{
					Code:    "EMPTY_SPECS",
					Target:  fmt.Sprintf("%s / %s", req.ID, sg.Name),
					Message: "仕様グループ内に specs が1件もありません",
				})
			}
			for _, spec := range sg.Specs {
				if strings.TrimSpace(spec.Statement) == "" {
					warnings = append(warnings, Warning{
						Code:    "MISSING_SPEC_STATEMENT",
						Target:  spec.ID,
						Message: "仕様の statement が未記載です",
					})
				}
				for _, img := range spec.Images {
					if !IsValidCSSWidth(img.Width) {
						warnings = append(warnings, Warning{
							Code:    "INVALID_IMAGE_WIDTH",
							Target:  spec.ID,
							Message: fmt.Sprintf("画像の width 指定が不正なため無視されます: %q", img.Width),
						})
					}
					rawPath := strings.TrimSpace(img.Path)
					if rawPath == "" {
						warnings = append(warnings, Warning{
							Code:    "MISSING_IMAGE_PATH",
							Target:  spec.ID,
							Message: "画像エントリの path が未記載です",
						})
						continue
					}
					if IsRemoteImageURL(rawPath) {
						if _, err := url.ParseRequestURI(rawPath); err != nil {
							warnings = append(warnings, Warning{
								Code:    "INVALID_IMAGE_URL",
								Target:  spec.ID,
								Message: fmt.Sprintf("画像 URL が不正です: %s", rawPath),
							})
						}
						continue
					}

					absImg, _, err := ResolveLocalImagePath(baseDir, rawPath)
					if err != nil {
						warnings = append(warnings, Warning{
							Code:    "INVALID_IMAGE_PATH",
							Target:  spec.ID,
							Message: err.Error(),
						})
						continue
					}

					// 安全なローカルパスであれば、後続のファイル監視対象にも登録できるよう収集する
					if _, exists := imageSet[absImg]; !exists {
						imageSet[absImg] = struct{}{}
						localImages = append(localImages, absImg)
					}

					if baseDir != "" {
						info, statErr := os.Stat(absImg)
						if statErr != nil {
							warnings = append(warnings, Warning{
								Code:    "IMAGE_NOT_FOUND",
								Target:  spec.ID,
								Message: fmt.Sprintf("参照されているローカル画像ファイルが見つかりません: %s", rawPath),
							})
						} else if info.IsDir() {
							warnings = append(warnings, Warning{
								Code:    "IMAGE_IS_DIR",
								Target:  spec.ID,
								Message: fmt.Sprintf("画像パスがディレクトリを指しています: %s", rawPath),
							})
						}
					}
				}
			}
		}

		for _, child := range req.Children {
			validateReq(child)
		}
	}

	for gIdx, g := range doc.Groups {
		if strings.TrimSpace(g.Name) == "" {
			warnings = append(warnings, Warning{
				Code:    "MISSING_GROUP_NAME",
				Target:  fmt.Sprintf("groups[%d]", gIdx+1),
				Message: "要求グループ名（name）が未記載です",
			})
		}
		if len(g.Requirements) == 0 {
			warnings = append(warnings, Warning{
				Code:    "EMPTY_REQUIREMENTS",
				Target:  fmt.Sprintf("groups[%d]", gIdx+1),
				Message: "要求グループ内に requirements が1件もありません",
			})
		}
		for _, req := range g.Requirements {
			validateReq(req)
		}
	}

	return warnings, localImages
}

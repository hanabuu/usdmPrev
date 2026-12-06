package render

import (
	"bytes"
	"fmt"
	"html/template"
	"net/url"
	"strconv"
	"strings"

	"usdm-preview/internal/model"
	"usdm-preview/internal/parser"
)

// Options は USDM ドキュメントの HTML レンダリング時の設定を保持する。
type Options struct {
	BaseDir      string // ローカル画像パス解決の基準ディレクトリ
	AssetVersion int64  // 画像 URL に付与するキャッシュバスティング用バージョン番号
}

type documentView struct {
	Category string
	Stats    model.Stats
	Groups   []groupView
}

type groupView struct {
	Name         string
	Requirements []requirementView
}

type requirementView struct {
	ID          string
	Depth       int
	IsChild     bool
	SplitBy     string
	Statement   string
	Reason      string
	Description string
	HasBody     bool
	SpecGroups  []specGroupView
	Children    []requirementView
}

type specGroupView struct {
	Name  string
	Specs []specView
}

type specView struct {
	ID          string
	Prefix      string
	Statement   string
	Description string
	Images      []imageView
}

type imageView struct {
	Src      string
	Alt      string
	Caption  string
	Style    template.CSS
	RawPath  string
	IsValid  bool
	ErrorMsg string
}

var usdmBodyTmpl = template.Must(template.New("usdm_body").Parse(`
<div class="usdm-sheet">
  <div class="usdm-category-bar">
    <span class="usdm-label">カテゴリ</span>
    <h2 class="usdm-category-title">{{if .Category}}{{.Category}}{{else}}<span class="muted">（カテゴリ未設定）</span>{{end}}</h2>
  </div>

  {{if not .Groups}}
  <div class="empty-state">要求グループ（groups）が定義されていません。</div>
  {{end}}

  {{range .Groups}}
  <section class="usdm-group" data-group-name="{{.Name}}">
    <div class="usdm-group-header">
      <span class="group-pill">要求グループ</span>
      <h3 class="group-title">{{if .Name}}{{.Name}}{{else}}<span class="muted">（名称未設定）</span>{{end}}</h3>
    </div>
    <div class="usdm-group-body">
      {{range .Requirements}}
        {{template "requirement" .}}
      {{end}}
    </div>
  </section>
  {{end}}
</div>

{{define "requirement"}}
<article class="usdm-req {{if .IsChild}}is-child{{else}}is-root{{end}}" data-req-id="{{.ID}}" data-depth="{{.Depth}}">
  <div class="req-header">
    <div class="req-header-main">
      {{if .HasBody}}
      <button type="button" class="collapse-btn" data-toggle-req="{{.ID}}" aria-expanded="true" title="折りたたみ / 展開">▾</button>
      {{else}}
      <span class="collapse-spacer"></span>
      {{end}}
      <span class="req-kind">{{if .IsChild}}分割要求{{else}}要求{{end}}</span>
      <span class="id-badge req-id">{{.ID}}</span>
      {{if .SplitBy}}<span class="split-badge">分割: {{.SplitBy}}</span>{{end}}
      <div class="req-statement">{{if .Statement}}{{.Statement}}{{else}}<span class="muted">（statement 未記載）</span>{{end}}</div>
    </div>
  </div>

  <div class="req-meta-grid">
    <div class="meta-row {{if not .Reason}}meta-missing{{end}}">
      <div class="meta-key">理由</div>
      <div class="meta-val">{{if .Reason}}{{.Reason}}{{else}}<span class="missing-text">※ 未記載</span>{{end}}</div>
    </div>
    {{if .Description}}
    <div class="meta-row">
      <div class="meta-key">説明</div>
      <div class="meta-val">{{.Description}}</div>
    </div>
    {{end}}
  </div>

  {{if .HasBody}}
  <div class="req-body" data-req-body="{{.ID}}">
    {{if .SpecGroups}}
    <div class="spec-groups">
      {{range .SpecGroups}}
      <div class="usdm-spec-group">
        <div class="spec-group-header">
          <span class="spec-group-pill">仕様グループ</span>
          <span class="spec-group-name">{{if .Name}}{{.Name}}{{else}}（名称未設定）{{end}}</span>
        </div>
        <div class="spec-list">
          {{range .Specs}}
          <div class="usdm-spec" data-spec-id="{{.ID}}">
            <div class="spec-row">
              <div class="spec-prefix">{{if .Prefix}}{{.Prefix}}{{else}}・{{end}}</div>
              <div class="spec-id-col"><span class="id-badge spec-id">{{.ID}}</span></div>
              <div class="spec-content">
                <div class="spec-statement">{{if .Statement}}{{.Statement}}{{else}}<span class="muted">（statement 未記載）</span>{{end}}</div>
                {{if .Description}}
                <div class="spec-description">{{.Description}}</div>
                {{end}}
                {{if .Images}}
                <div class="spec-images">
                  {{range .Images}}
                  <figure class="spec-figure">
                    {{if .IsValid}}
                    <img src="{{.Src}}" alt="{{.Alt}}"{{if .Style}} style="{{.Style}}"{{end}} loading="lazy" data-zoomable="1" onerror="this.classList.add('img-broken'); this.nextElementSibling && this.nextElementSibling.classList.add('show-img-err');">
                    <div class="img-load-error">画像を読み込めませんでした: {{.RawPath}}</div>
                    {{else}}
                    <div class="img-invalid-box">画像パスエラー: {{.ErrorMsg}}</div>
                    {{end}}
                    {{if .Caption}}
                    <figcaption class="spec-figcaption">{{.Caption}}</figcaption>
                    {{end}}
                  </figure>
                  {{end}}
                </div>
                {{end}}
              </div>
            </div>
          </div>
          {{end}}
        </div>
      </div>
      {{end}}
    </div>
    {{end}}

    {{if .Children}}
    <div class="req-children">
      {{range .Children}}
        {{template "requirement" .}}
      {{end}}
    </div>
    {{end}}
  </div>
  {{end}}
</article>
{{end}}
`))

// RenderHTML はパース済み USDM ドキュメントをプレビュー表示用の HTML フラグメントへ変換する。
// html/template を介して出力するため、ユーザー記述文字列はすべて自動的に HTML エスケープされる。
//
// 引数:
//   - doc: レンダリング対象の USDM ドキュメント（nil の場合は空状態メッセージを返す）
//   - opts: 基準ディレクトリやキャッシュバスティング番号を含む描画オプション
//
// 戻り値:
//   - string: 生成された HTML フラグメント文字列
//   - error: テンプレート実行時のエラー
func RenderHTML(doc *model.Document, opts Options) (string, error) {
	if doc == nil {
		return `<div class="empty-state">表示可能な USDM データがありません。</div>`, nil
	}

	view := buildDocumentView(doc, opts)
	var buf bytes.Buffer
	if err := usdmBodyTmpl.Execute(&buf, view); err != nil {
		return "", fmt.Errorf("HTMLレンダリングエラー: %w", err)
	}
	return buf.String(), nil
}

// buildDocumentView はドメインモデル doc をテンプレート描画用の documentView へ変換する。
//
// 引数:
//   - doc: 変換元の USDM ドキュメント
//   - opts: 描画オプション
//
// 戻り値:
//   - documentView: テンプレートへ渡すルートビューモデル
func buildDocumentView(doc *model.Document, opts Options) documentView {
	view := documentView{
		Category: doc.Category,
		Groups:   make([]groupView, 0, len(doc.Groups)),
	}

	for _, g := range doc.Groups {
		gv := groupView{
			Name:         g.Name,
			Requirements: make([]requirementView, 0, len(g.Requirements)),
		}
		for _, req := range g.Requirements {
			gv.Requirements = append(gv.Requirements, buildRequirementView(req, 0, opts))
		}
		view.Groups = append(view.Groups, gv)
	}
	return view
}

// buildRequirementView は要求および再帰的な分割要求（children）をテンプレート用の requirementView へ変換する。
//
// 引数:
//   - req: 変換元の要求モデル
//   - depth: ネストの深さ（トップレベル要求は 0、分割要求は 1 以上）
//   - opts: 描画オプション
//
// 戻り値:
//   - requirementView: 階層展開された要求ビューモデル
func buildRequirementView(req model.Requirement, depth int, opts Options) requirementView {
	rv := requirementView{
		ID:          req.ID,
		Depth:       depth,
		IsChild:     depth > 0,
		SplitBy:     strings.TrimSpace(req.SplitBy),
		Statement:   req.Statement,
		Reason:      req.Reason,
		Description: req.Description,
		SpecGroups:  make([]specGroupView, 0, len(req.SpecGroups)),
		Children:    make([]requirementView, 0, len(req.Children)),
	}

	for _, sg := range req.SpecGroups {
		sgv := specGroupView{
			Name:  sg.Name,
			Specs: make([]specView, 0, len(sg.Specs)),
		}
		for _, spec := range sg.Specs {
			sv := specView{
				ID:          spec.ID,
				Prefix:      strings.TrimSpace(spec.Prefix),
				Statement:   spec.Statement,
				Description: spec.Description,
				Images:      make([]imageView, 0, len(spec.Images)),
			}
			for _, img := range spec.Images {
				sv.Images = append(sv.Images, buildImageView(img, spec.Statement, opts))
			}
			sgv.Specs = append(sgv.Specs, sv)
		}
		rv.SpecGroups = append(rv.SpecGroups, sgv)
	}

	for _, child := range req.Children {
		rv.Children = append(rv.Children, buildRequirementView(child, depth+1, opts))
	}

	// 仕様グループまたは子要求のいずれかが存在する場合のみ折りたたみボタンを表示する
	rv.HasBody = len(rv.SpecGroups) > 0 || len(rv.Children) > 0
	return rv
}

// buildImageView は仕様に紐づく画像情報から、安全な img src・alt 補完・CSS width を持つ imageView を構築する。
//
// 引数:
//   - img: 変換元の画像モデル
//   - specStatement: alt 省略時のフォールバック候補となる仕様本文
//   - opts: 基準ディレクトリとキャッシュバスティング番号を含む描画オプション
//
// 戻り値:
//   - imageView: 検証結果および表示用属性を含む画像ビューモデル
func buildImageView(img model.Image, specStatement string, opts Options) imageView {
	// alt が空の場合は caption -> 仕様 statement -> 既定文言の順で補完する
	alt := strings.TrimSpace(img.Alt)
	if alt == "" {
		alt = strings.TrimSpace(img.Caption)
	}
	if alt == "" {
		alt = strings.TrimSpace(specStatement)
	}
	if alt == "" {
		alt = "仕様図"
	}

	// 安全な CSS width トークンの場合のみインライン style として反映する
	var style template.CSS
	if w := strings.TrimSpace(img.Width); w != "" && parser.IsValidCSSWidth(w) {
		style = template.CSS(fmt.Sprintf("width: %s; max-width: 100%%;", w))
	}

	rawPath := strings.TrimSpace(img.Path)
	if rawPath == "" {
		return imageView{
			Caption:  img.Caption,
			Alt:      alt,
			RawPath:  rawPath,
			IsValid:  false,
			ErrorMsg: "画像パスが空です",
		}
	}

	// http(s) の外部 URL はそのまま img src として扱う
	if parser.IsRemoteImageURL(rawPath) {
		return imageView{
			Src:     rawPath,
			Alt:     alt,
			Caption: img.Caption,
			Style:   style,
			RawPath: rawPath,
			IsValid: true,
		}
	}

	// ローカル画像パスはトラバーサル検証したうえで /assets エンドポイント向け URL へ書き換える
	_, cleanRel, err := parser.ResolveLocalImagePath(opts.BaseDir, rawPath)
	if err != nil {
		return imageView{
			Caption:  img.Caption,
			Alt:      alt,
			RawPath:  rawPath,
			IsValid:  false,
			ErrorMsg: err.Error(),
		}
	}

	vParam := strconv.FormatInt(opts.AssetVersion, 10)
	src := "/assets?path=" + url.QueryEscape(cleanRel) + "&v=" + vParam

	return imageView{
		Src:     src,
		Alt:     alt,
		Caption: img.Caption,
		Style:   style,
		RawPath: rawPath,
		IsValid: true,
	}
}

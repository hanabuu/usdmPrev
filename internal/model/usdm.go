package model

import "fmt"

// Document はパース済みの USDM 仕様ドキュメント全体を表す。
type Document struct {
	Category string  `yaml:"category"`
	Groups   []Group `yaml:"groups"`
}

// Group は USDM ドキュメント内の要求グループを表す。
type Group struct {
	Name         string        `yaml:"name"`
	Requirements []Requirement `yaml:"requirements"`
}

// Requirement は USDM の要求（再帰的な分割要求および仕様グループを内包可能）を表す。
type Requirement struct {
	ID          string        `yaml:"-"`            // 自動採番された ID（YAML からは読み込まない）
	RawID       string        `yaml:"id,omitempty"` // YAML 上に誤って書かれた id を検出・警告するための保持用
	SplitBy     string        `yaml:"split_by"`
	Statement   string        `yaml:"statement"`
	Reason      string        `yaml:"reason"`
	Description string        `yaml:"description"`
	Children    []Requirement `yaml:"children"`
	SpecGroups  []SpecGroup   `yaml:"spec_groups"`
}

// SpecGroup は要求にぶら下がる仕様グループを表す。
type SpecGroup struct {
	Name  string `yaml:"name"`
	Specs []Spec `yaml:"specs"`
}

// Spec は仕様グループ配下の具体的な仕様項目を表す。
type Spec struct {
	ID          string  `yaml:"-"`            // 自動採番された ID（YAML からは読み込まない）
	RawID       string  `yaml:"id,omitempty"` // YAML 上に誤って書かれた id を検出・警告するための保持用
	Prefix      string  `yaml:"prefix"`
	Statement   string  `yaml:"statement"`
	Description string  `yaml:"description"`
	Images      []Image `yaml:"images"`
}

// Image は仕様項目に添付される参照画像を表す。
type Image struct {
	Path    string `yaml:"path"`
	Alt     string `yaml:"alt"`
	Caption string `yaml:"caption"`
	Width   string `yaml:"width"`
}

// Stats は ID 採番済み USDM ドキュメント内の各要素件数の集計を表す。
type Stats struct {
	GroupCount       int
	RequirementCount int
	SpecGroupCount   int
	SpecCount        int
	ImageCount       int
}

// IDScheme は要求 ID および仕様 ID の決定論的な採番フォーマットを定義する。
type IDScheme struct {
	ReqPrefix  string // 要求 ID のプレフィックス（例: "REQ-"）
	ReqWidth   int    // 要求番号のゼロ埋め桁数（例: 3 -> "001"）
	ChildSep   string // 分割要求 ID の連結区切り文字（例: "-"）
	SpecPrefix string // 仕様 ID のプレフィックス（例: "SPEC-"）
	SpecWidth  int    // 仕様番号のゼロ埋め桁数（例: 3 -> "001"）
}

// DefaultIDScheme は標準の USDM 自動採番フォーマット（REQ-001, REQ-001-1, SPEC-001）を返す。
//
// 戻り値:
//   - IDScheme: 標準設定で初期化された採番スキーム
func DefaultIDScheme() IDScheme {
	return IDScheme{
		ReqPrefix:  "REQ-",
		ReqWidth:   3,
		ChildSep:   "-",
		SpecPrefix: "SPEC-",
		SpecWidth:  3,
	}
}

// FormatRootRequirement は 1 始まりのトップレベル要求連番を ID 文字列へ整形する。
//
// 引数:
//   - index: 1 始まりの要求出現連番
//
// 戻り値:
//   - string: 整形された要求 ID（例: "REQ-001"）
func (s IDScheme) FormatRootRequirement(index int) string {
	return fmt.Sprintf("%s%0*d", s.ReqPrefix, s.ReqWidth, index)
}

// FormatChildRequirement は親要求 ID と子要求連番から分割要求 ID を生成する。
//
// 引数:
//   - parentID: 親要求の ID（例: "REQ-001"）
//   - index: 親配下における 1 始まりの出現連番
//
// 戻り値:
//   - string: 整形された分割要求 ID（例: "REQ-001-1"）
func (s IDScheme) FormatChildRequirement(parentID string, index int) string {
	return fmt.Sprintf("%s%s%d", parentID, s.ChildSep, index)
}

// FormatSpec は 1 始まりの仕様連番を ID 文字列へ整形する。
//
// 引数:
//   - index: 1 始まりの仕様出現連番
//
// 戻り値:
//   - string: 整形された仕様 ID（例: "SPEC-001"）
func (s IDScheme) FormatSpec(index int) string {
	return fmt.Sprintf("%s%0*d", s.SpecPrefix, s.SpecWidth, index)
}

// AssignIDs は doc 内のすべての要求（再帰的な分割要求を含む）および仕様に対し、
// 出現順に決定論的な ID を採番して埋め込み、集計統計を返す。
//
// 引数:
//   - doc: 採番対象の USDM ドキュメント（nil の場合は空の Stats を返す）
//   - scheme: 採番フォーマット設定（全項目がゼロ値の場合は DefaultIDScheme を適用）
//
// 戻り値:
//   - Stats: グループ数・要求数・仕様グループ数・仕様数・画像数の集計結果
func AssignIDs(doc *Document, scheme IDScheme) Stats {
	if doc == nil {
		return Stats{}
	}
	if scheme.ReqPrefix == "" && scheme.SpecPrefix == "" && scheme.ReqWidth == 0 && scheme.SpecWidth == 0 {
		scheme = DefaultIDScheme()
	}

	var stats Stats
	stats.GroupCount = len(doc.Groups)

	// ドキュメント全体を通して一意・決定的になる連番カウンタ
	reqCounter := 0
	specCounter := 0

	// 要求ツリーを深さ優先で走査し、親ID -> 自仕様 -> 子要求の順に採番する
	var walkReq func(req *Requirement, parentID string, childIdx int)
	walkReq = func(req *Requirement, parentID string, childIdx int) {
		stats.RequirementCount++
		if parentID == "" {
			reqCounter++
			req.ID = scheme.FormatRootRequirement(reqCounter)
		} else {
			req.ID = scheme.FormatChildRequirement(parentID, childIdx)
		}

		for sgIdx := range req.SpecGroups {
			stats.SpecGroupCount++
			sg := &req.SpecGroups[sgIdx]
			for sIdx := range sg.Specs {
				specCounter++
				spec := &sg.Specs[sIdx]
				spec.ID = scheme.FormatSpec(specCounter)
				stats.SpecCount++
				stats.ImageCount += len(spec.Images)
			}
		}

		for cIdx := range req.Children {
			walkReq(&req.Children[cIdx], req.ID, cIdx+1)
		}
	}

	for gIdx := range doc.Groups {
		g := &doc.Groups[gIdx]
		for rIdx := range g.Requirements {
			walkReq(&g.Requirements[rIdx], "", 0)
		}
	}

	return stats
}

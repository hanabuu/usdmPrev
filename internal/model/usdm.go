package model

import "fmt"

// Document represents a parsed USDM specification document.
type Document struct {
	Category string  `yaml:"category"`
	Groups   []Group `yaml:"groups"`
}

// Group represents a requirement group in a USDM document.
type Group struct {
	Name         string        `yaml:"name"`
	Requirements []Requirement `yaml:"requirements"`
}

// Requirement represents a USDM requirement, which may recursively contain
// split child requirements and/or specification groups.
type Requirement struct {
	ID          string        `yaml:"-"`
	RawID       string        `yaml:"id,omitempty"`
	SplitBy     string        `yaml:"split_by"`
	Statement   string        `yaml:"statement"`
	Reason      string        `yaml:"reason"`
	Description string        `yaml:"description"`
	Children    []Requirement `yaml:"children"`
	SpecGroups  []SpecGroup   `yaml:"spec_groups"`
}

// SpecGroup represents a specification group belonging to a requirement.
type SpecGroup struct {
	Name  string `yaml:"name"`
	Specs []Spec `yaml:"specs"`
}

// Spec represents a concrete specification item under a specification group.
type Spec struct {
	ID          string  `yaml:"-"`
	RawID       string  `yaml:"id,omitempty"`
	Prefix      string  `yaml:"prefix"`
	Statement   string  `yaml:"statement"`
	Description string  `yaml:"description"`
	Images      []Image `yaml:"images"`
}

// Image represents a reference image attached to a specification item.
type Image struct {
	Path    string `yaml:"path"`
	Alt     string `yaml:"alt"`
	Caption string `yaml:"caption"`
	Width   string `yaml:"width"`
}

// Stats summarizes item counts in an assigned USDM document.
type Stats struct {
	GroupCount       int
	RequirementCount int
	SpecGroupCount   int
	SpecCount        int
	ImageCount       int
}

// IDScheme controls how deterministic requirement and specification IDs are formatted.
type IDScheme struct {
	ReqPrefix  string
	ReqWidth   int
	ChildSep   string
	SpecPrefix string
	SpecWidth  int
}

// DefaultIDScheme returns the standard USDM auto-numbering scheme
// (REQ-001, REQ-001-1, SPEC-001).
func DefaultIDScheme() IDScheme {
	return IDScheme{
		ReqPrefix:  "REQ-",
		ReqWidth:   3,
		ChildSep:   "-",
		SpecPrefix: "SPEC-",
		SpecWidth:  3,
	}
}

// FormatRootRequirement formats a 1-based top-level requirement index.
func (s IDScheme) FormatRootRequirement(index int) string {
	return fmt.Sprintf("%s%0*d", s.ReqPrefix, s.ReqWidth, index)
}

// FormatChildRequirement formats a 1-based child requirement index under parentID.
func (s IDScheme) FormatChildRequirement(parentID string, index int) string {
	return fmt.Sprintf("%s%s%d", parentID, s.ChildSep, index)
}

// FormatSpec formats a 1-based specification index.
func (s IDScheme) FormatSpec(index int) string {
	return fmt.Sprintf("%s%0*d", s.SpecPrefix, s.SpecWidth, index)
}

// AssignIDs deterministically assigns auto-numbered IDs to all requirements
// (and recursive children) and specifications in document appearance order,
// returning aggregate document statistics.
func AssignIDs(doc *Document, scheme IDScheme) Stats {
	if doc == nil {
		return Stats{}
	}
	if scheme.ReqPrefix == "" && scheme.SpecPrefix == "" && scheme.ReqWidth == 0 && scheme.SpecWidth == 0 {
		scheme = DefaultIDScheme()
	}

	var stats Stats
	stats.GroupCount = len(doc.Groups)

	reqCounter := 0
	specCounter := 0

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

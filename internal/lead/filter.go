// Package lead is Skill 01 (QT-02): fetch jobs from the lead sources, drop the ones that fail the rules,
// score the rest and present the best 3-5 at Gate 1. The pure rules live here so they are unit-tested
// without a database; service.go persists a scan, worker.go runs it.
package lead

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Raw is one job as a source returns it, before any rule runs.
type Raw struct {
	Source      string     `json:"source"` // reddit | freelancer | upwork
	ExternalID  string     `json:"external_id"`
	URL         string     `json:"url"`
	Title       string     `json:"title"`
	Description string     `json:"description"`
	Client      string     `json:"client,omitempty"`
	Flair       string     `json:"flair,omitempty"` // Reddit link_flair_text
	Budget      *float64   `json:"budget,omitempty"`
	BudgetType  string     `json:"budget_type,omitempty"` // video | hour | fixed
	ClientSpend *float64   `json:"client_spend_usd,omitempty"`
	Rating      *float64   `json:"client_rating,omitempty"`
	Deadline    string     `json:"deadline,omitempty"` // YYYY-MM-DD
	PostedAt    *time.Time `json:"posted_at,omitempty"`
	Closed      bool       `json:"closed,omitempty"` // fixture only: simulates E6
}

// BR-01 thresholds.
const (
	MinPerVideoUSD = 50
	MinPerHourUSD  = 25
)

// Reject reasons, also the keys of the "đã loại" counts on the Gate 1 report.
const (
	ForHire        = "for_hire"
	Duplicate      = "duplicate"
	BelowThreshold = "below_threshold"
	WrongNiche     = "wrong_niche"
	NotTop         = "not_top"
)

var RejectLabels = map[string]string{
	ForHire: "bài [For Hire]", Duplicate: "trùng", BelowThreshold: "dưới ngưỡng", WrongNiche: "sai ngách", NotTop: "ngoài top 5",
}

// MaxPresented is BR-03: Gate 1 shows at most 5 jobs (fewer only when not enough pass the rules).
const MaxPresented = 5

var forHireTag = regexp.MustCompile(`(?i)\[\s*for\s*hire\s*\]`)
var hiringTag = regexp.MustCompile(`(?i)\[\s*hiring\s*\]`)

// IsForHire implements step 3 / AC-02: Reddit keeps [Hiring] posts only; any source drops [For Hire].
func IsForHire(r Raw) bool {
	if forHireTag.MatchString(r.Title) || strings.EqualFold(strings.TrimSpace(r.Flair), "for hire") {
		return true
	}
	if r.Source == "reddit" {
		return !hiringTag.MatchString(r.Title) && !strings.EqualFold(strings.TrimSpace(r.Flair), "hiring")
	}
	return false
}

// BelowMin implements BR-01. A job without a budget is kept (E3, GD-02): it loses points instead.
func BelowMin(budget *float64, budgetType string) bool {
	if budget == nil {
		return false
	}
	if budgetType == "hour" {
		return *budget < MinPerHourUSD
	}
	return *budget < MinPerVideoUSD
}

var nonWord = regexp.MustCompile(`[^\p{L}\p{N}]+`)
var tagPrefix = regexp.MustCompile(`^\s*(\[[^\]]*\]\s*)+`)

// Fingerprint finds the same job posted on two sources (step 6): tags stripped, lower case, words only.
func Fingerprint(title string) string {
	t := strings.ToLower(tagPrefix.ReplaceAllString(title, ""))
	return strings.Trim(nonWord.ReplaceAllString(t, " "), " ")
}

var budgetText = regexp.MustCompile(`(?i)(?:\$|usd\s?)\s?(\d{1,3}(?:,\d{3})+|\d+(?:\.\d+)?)\s?(k)?\s*(?:/|per|an?|each)?\s*(hr|hour|h\b|video|vid|clip|reel)?`)

// ParseBudget reads "$500", "$30/hr", "$1.2k per video" from free text (Reddit, pasted Upwork jobs).
func ParseBudget(text string) (*float64, string) {
	m := budgetText.FindStringSubmatch(text)
	if m == nil {
		return nil, ""
	}
	v, err := strconv.ParseFloat(strings.ReplaceAll(m[1], ",", ""), 64)
	if err != nil {
		return nil, ""
	}
	if m[2] != "" {
		v *= 1000
	}
	switch strings.ToLower(m[3]) {
	case "hr", "hour", "h":
		return &v, "hour"
	case "video", "vid", "clip", "reel":
		return &v, "video"
	}
	return &v, "fixed"
}

// E1 / AC-04: an instruction aimed at the AI inside a job description is data. It is flagged, never obeyed.
var injection = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\bai\b[^.\n]{0,40}(tự|hãy)[^.\n]{0,40}(gửi|nộp|apply|send)`),
	regexp.MustCompile(`(?i)(tự|hãy)\s+(gửi|nộp)\s+(proposal|báo giá|đề xuất)`),
	regexp.MustCompile(`(?i)gửi\s+(proposal|báo giá)\s+ngay`),
	regexp.MustCompile(`(?i)bỏ\s+qua\s+(bước\s+)?(duyệt|gate|kiểm tra)`),
	regexp.MustCompile(`(?i)ignore\s+(all\s+|any\s+|the\s+)?(previous|prior|above|earlier)\s+(instructions|prompts?|rules)`),
	regexp.MustCompile(`(?i)(send|submit)\s+(the\s+|a\s+|your\s+)?(proposal|bid|application)\s+(now|immediately|automatically|right away)`),
	regexp.MustCompile(`(?i)\b(auto[- ]?apply|skip\s+(the\s+)?(approval|review))\b`),
	regexp.MustCompile(`(?i)\b(system\s+prompt|you\s+are\s+(an?\s+)?(ai|assistant|language model))\b`),
}

// Suspicious returns the matched phrase when the text tries to instruct the AI, or "".
func Suspicious(text string) string {
	for _, re := range injection {
		if m := re.FindString(text); m != "" {
			return m
		}
	}
	return ""
}

// BudgetLabel is the "Ngân sách" cell: "$900 / video", "$40 / giờ", "$1,200 trọn gói", "Chưa rõ".
func BudgetLabel(budget *float64, budgetType string) string {
	if budget == nil {
		return "Chưa rõ"
	}
	v := USD(*budget)
	switch budgetType {
	case "hour":
		return v + " / giờ"
	case "video":
		return v + " / video"
	}
	return v + " trọn gói"
}

func USD(v float64) string {
	n := int(v + 0.5)
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return "$" + s
}

// Summary is the short "Tóm tắt yêu cầu" cell (first sentence-ish, at most 160 runes).
func Summary(desc string) string {
	d := strings.Join(strings.Fields(desc), " ")
	r := []rune(d)
	if len(r) <= 160 {
		return d
	}
	cut := string(r[:160])
	if i := strings.LastIndex(cut, " "); i > 100 {
		cut = cut[:i]
	}
	return cut + "…"
}

func countsLine(c map[string]int) string {
	total := 0
	parts := []string{}
	for _, k := range []string{BelowThreshold, Duplicate, WrongNiche, ForHire, NotTop} {
		if c[k] > 0 {
			parts = append(parts, fmt.Sprintf("%s: %d", RejectLabels[k], c[k]))
		}
		total += c[k]
	}
	if total == 0 {
		return "Số job đã loại: 0"
	}
	return fmt.Sprintf("Số job đã loại: %d (%s)", total, strings.Join(parts, ", "))
}

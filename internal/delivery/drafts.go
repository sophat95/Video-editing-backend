// Package delivery is Skill 06 (QT-07): the editing-PC agent finds the Master in 04_exports, checks it with FFmpeg
// (black frames, aspect ratio / resolution against the client's specs, audio peaks at 0 dBFS) and cuts a 15 s demo
// with subtitles into a NEW file; the server writes the delivery message, the 48 h follow-up and the LinkedIn /
// Facebook / X captions as drafts the CEO edits at Gate 6. Nothing is ever sent or posted by the system (BR-06).
package delivery

import (
	"fmt"
	"strings"
	"time"
)

// Draft keys; the Gate 6 decision may carry edited versions of these.
var DraftKeys = []string{"delivery", "followup", "linkedin", "facebook", "x"}

type Highlight struct {
	T    float64 `json:"t"`
	Text string  `json:"text"`
}

type draftIn struct {
	Client, Job, Niche, Package, Lang string
	Master                            string
	Resolution                        string
	DurationSec                       float64
	Highlights                        []Highlight
	FreeRevisions                     *int
	RevisionFee                       *float64
	FollowUpOn                        time.Time
}

func tc(sec float64) string {
	s := int(sec + 0.5)
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%02d:%02d", s/60, s%60)
}

func vietnamese(lang string) bool {
	l := strings.ToLower(lang)
	return strings.Contains(l, "việt") || strings.Contains(l, "viet") || l == "vi"
}

// drafts returns the 5 texts in the client's language (QT-07 Q-03 default: the language typed at "khách đồng ý").
func drafts(d draftIn) map[string]string {
	vi := vietnamese(d.Lang)
	hl := []string{}
	for _, h := range d.Highlights {
		if len(hl) >= 5 {
			break
		}
		hl = append(hl, fmt.Sprintf("- %s %s", tc(h.T), strings.TrimSpace(h.Text)))
	}
	if len(hl) == 0 {
		if vi {
			hl = append(hl, "- [mốc thời gian] [điểm nhấn]")
		} else {
			hl = append(hl, "- [timecode] [highlight]")
		}
	}
	rev := ""
	switch {
	case d.FreeRevisions != nil && vi:
		rev = fmt.Sprintf("Gói đã gồm %d lần sửa miễn phí", *d.FreeRevisions)
		if d.RevisionFee != nil {
			rev += fmt.Sprintf("; từ lần sau là $%.0f mỗi lần", *d.RevisionFee)
		}
		rev += ". Anh/chị chỉ cần gửi mốc thời gian và nội dung cần sửa."
	case d.FreeRevisions != nil:
		rev = fmt.Sprintf("Your package includes %d free revision rounds", *d.FreeRevisions)
		if d.RevisionFee != nil {
			rev += fmt.Sprintf("; further rounds are $%.0f each", *d.RevisionFee)
		}
		rev += ". Just reply with the timecodes and what you would like changed."
	case vi:
		rev = "Nếu cần chỉnh sửa, anh/chị gửi mốc thời gian và nội dung cần sửa."
	default:
		rev = "If anything needs changing, just reply with the timecodes and what you would like changed."
	}
	file := fmt.Sprintf("%s (%s, %s)", d.Master, d.Resolution, tc(d.DurationSec))
	out := map[string]string{}
	if vi {
		out["delivery"] = fmt.Sprintf("Chào %s,\n\nVideo \"%s\" đã hoàn thành. Cảm ơn anh/chị đã tin tưởng.\n\nFile: %s\nLink tải: [link tải]\n\nĐiểm nhấn:\n%s\n\n%s\n\nTrân trọng,\n[tên]",
			d.Client, d.Job, file, strings.Join(hl, "\n"), rev)
		out["followup"] = fmt.Sprintf("Chào %s,\n\nĐã hai ngày kể từ khi bên em giao video \"%s\". Hy vọng video đã giúp ích cho anh/chị. Nếu hài lòng, anh/chị cho bên em xin một đánh giá 5 sao trên nền tảng nhé, điều đó giúp bên em rất nhiều.\n\nCảm ơn anh/chị,\n[tên]", d.Client, d.Job)
		out["linkedin"] = fmt.Sprintf("Case study: %s cho %s (%s).\n\nThách thức: kể câu chuyện sản phẩm rõ ràng trong %s.\nCách làm: dựng theo nhịp, chữ động và chuyển cảnh gọn.\nKết quả: một video sẵn sàng cho ra mắt.\n\n#VideoEditing #MotionDesign #%s",
			d.Job, d.Client, d.Niche, tc(d.DurationSec), strings.ReplaceAll(d.Niche, " ", ""))
		out["facebook"] = fmt.Sprintf("Vừa hoàn thành \"%s\" cho %s Ngắn, rõ, đúng nhịp. Xem bản demo 15 giây bên dưới!", d.Job, d.Client)
		out["x"] = fmt.Sprintf("Mới giao: \"%s\" cho %s. Demo 15 giây #%s", d.Job, d.Client, strings.ReplaceAll(d.Niche, " ", ""))
	} else {
		out["delivery"] = fmt.Sprintf("Hi %s team,\n\nThe final video for \"%s\" is ready. Thank you for working with us.\n\nFile: %s\nDownload: [download link]\n\nHighlights:\n%s\n\n%s\n\nBest regards,\n[name]",
			d.Client, d.Job, file, strings.Join(hl, "\n"), rev)
		out["followup"] = fmt.Sprintf("Hi %s team,\n\nIt has been two days since we delivered \"%s\". I hope it is working well for you. If you were happy with the work, a short 5-star review on the platform would help us a lot.\n\nThanks again,\n[name]", d.Client, d.Job)
		out["linkedin"] = fmt.Sprintf("Case study: %s for %s (%s).\n\nChallenge: tell the product story clearly in %s.\nApproach: beat-driven edit, kinetic type and clean transitions.\nResult: a launch-ready video.\n\n#VideoEditing #MotionDesign #%s",
			d.Job, d.Client, d.Niche, tc(d.DurationSec), strings.ReplaceAll(d.Niche, " ", ""))
		out["facebook"] = fmt.Sprintf("Just wrapped \"%s\" for %s Short, clear and on beat. Watch the 15-second demo below!", d.Job, d.Client)
		out["x"] = fmt.Sprintf("Just delivered: \"%s\" for %s. 15-second demo #%s", d.Job, d.Client, strings.ReplaceAll(d.Niche, " ", ""))
	}
	if r := []rune(out["x"]); len(r) > 280 {
		out["x"] = string(r[:279]) + "…"
	}
	return out
}

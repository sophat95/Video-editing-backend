package assets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// FigmaExport is one frame the agent downloads into 02_assets/figma (the URL is Figma's own short-lived image link).
type FigmaExport struct {
	Name   string `json:"name"`
	NodeID string `json:"node_id"`
	Format string `json:"format"` // png | svg
	URL    string `json:"url"`
}

// Exporter resolves a Figma design link into image URLs (QT-05 §15: GET /v1/images/:file_key?ids=...).
type Exporter interface {
	Export(ctx context.Context, link string) ([]FigmaExport, error)
}

var ErrNoFigmaToken = errors.New("chưa có FIGMA_TOKEN trên máy chủ")

var figmaLink = regexp.MustCompile(`^https://(?:www\.)?figma\.com/(?:design|file|proto)/([A-Za-z0-9]{10,64})`)

const maxFrames = 10

// ParseLink returns the file key and the node id of a Figma link ("node-id=12-34" in the URL → "12:34").
func ParseLink(link string) (key, node string, err error) {
	m := figmaLink.FindStringSubmatch(link)
	if m == nil {
		return "", "", fmt.Errorf("link Figma không hợp lệ")
	}
	if u, e := url.Parse(link); e == nil {
		node = strings.ReplaceAll(u.Query().Get("node-id"), "-", ":")
	}
	return m[1], node, nil
}

// Figma calls the REST API with a personal access token. Without a node id it exports the frames of the first page.
type Figma struct {
	Token   string
	BaseURL string // https://api.figma.com
	HTTP    *http.Client
}

func (f Figma) get(ctx context.Context, path string, out any) error {
	base := f.BaseURL
	if base == "" {
		base = "https://api.figma.com"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Figma-Token", f.Token)
	c := f.HTTP
	if c == nil {
		c = &http.Client{Timeout: 60 * time.Second}
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	switch {
	case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized:
		return fmt.Errorf("token sai hoặc không có quyền xem file (HTTP %d)", resp.StatusCode)
	case resp.StatusCode == http.StatusNotFound:
		return fmt.Errorf("không tìm thấy file hoặc frame (HTTP 404)")
	case resp.StatusCode >= 300:
		return fmt.Errorf("Figma trả HTTP %d", resp.StatusCode)
	}
	return json.Unmarshal(body, out)
}

func (f Figma) Export(ctx context.Context, link string) ([]FigmaExport, error) {
	if f.Token == "" {
		return nil, ErrNoFigmaToken
	}
	key, node, err := ParseLink(link)
	if err != nil {
		return nil, err
	}
	type nodeT struct {
		ID       string  `json:"id"`
		Name     string  `json:"name"`
		Type     string  `json:"type"`
		Children []nodeT `json:"children"`
	}
	names := map[string]string{}
	var ids []string
	if node != "" {
		var r struct {
			Nodes map[string]struct {
				Document nodeT `json:"document"`
			} `json:"nodes"`
		}
		if err := f.get(ctx, "/v1/files/"+key+"/nodes?ids="+url.QueryEscape(node), &r); err != nil {
			return nil, err
		}
		n, ok := r.Nodes[node]
		if !ok {
			return nil, fmt.Errorf("frame %s không tồn tại", node)
		}
		ids, names[node] = []string{node}, n.Document.Name
	} else {
		var r struct {
			Document nodeT `json:"document"`
		}
		if err := f.get(ctx, "/v1/files/"+key+"?depth=2", &r); err != nil {
			return nil, err
		}
		for _, page := range r.Document.Children {
			for _, c := range page.Children {
				if (c.Type == "FRAME" || c.Type == "COMPONENT") && len(ids) < maxFrames {
					ids = append(ids, c.ID)
					names[c.ID] = c.Name
				}
			}
			if len(ids) > 0 {
				break
			}
		}
		if len(ids) == 0 {
			return nil, fmt.Errorf("trang đầu của file không có frame nào")
		}
	}
	var out []FigmaExport
	for _, format := range []string{"png", "svg"} {
		q := "?ids=" + url.QueryEscape(strings.Join(ids, ",")) + "&format=" + format
		if format == "png" {
			q += "&scale=2"
		}
		var r struct {
			Err    any               `json:"err"`
			Images map[string]string `json:"images"`
		}
		if err := f.get(ctx, "/v1/images/"+key+q, &r); err != nil {
			return nil, err
		}
		for _, id := range ids {
			if u := r.Images[id]; u != "" {
				out = append(out, FigmaExport{Name: names[id], NodeID: id, Format: format, URL: u})
			}
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("Figma không trả ảnh nào cho các frame đã chọn")
	}
	return out, nil
}

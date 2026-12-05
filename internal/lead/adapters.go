package lead

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Real adapters (M4.1). They run only when their credentials are set; the payload mapping follows the
// public API docs and is checked against live data in M4.4 (roadmap 2.3), once the keys exist.

const userAgent = "server:creative-agency-os:v1 (lead reader)"

func getJSON(ctx context.Context, hc *http.Client, req *http.Request, out any) error {
	req = req.WithContext(ctx)
	req.Header.Set("User-Agent", userAgent)
	res, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", res.StatusCode)
	}
	return json.Unmarshal(body, out)
}

// Reddit reads new posts of the configured subreddits through the official OAuth API (BR-05: no scraping).
type Reddit struct {
	ClientID, Secret string
	Subreddits       []string
	HTTP             *http.Client
	AuthURL, APIURL  string // overridable in tests
}

func (r Reddit) Name() string { return "reddit" }

func (r Reddit) client() *http.Client {
	if r.HTTP != nil {
		return r.HTTP
	}
	return &http.Client{Timeout: 20 * time.Second}
}

func (r Reddit) token(ctx context.Context) (string, error) {
	u := r.AuthURL
	if u == "" {
		u = "https://www.reddit.com/api/v1/access_token"
	}
	req, _ := http.NewRequest(http.MethodPost, u, strings.NewReader("grant_type=client_credentials"))
	req.SetBasicAuth(r.ClientID, r.Secret)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	if err := getJSON(ctx, r.client(), req, &tok); err != nil {
		return "", fmt.Errorf("token: %w", err)
	}
	if tok.AccessToken == "" {
		return "", fmt.Errorf("token: empty")
	}
	return tok.AccessToken, nil
}

func (r Reddit) Fetch(ctx context.Context, since time.Time) ([]Raw, error) {
	if r.ClientID == "" || r.Secret == "" {
		return nil, ErrNoCredentials
	}
	tok, err := r.token(ctx)
	if err != nil {
		return nil, err
	}
	api := r.APIURL
	if api == "" {
		api = "https://oauth.reddit.com"
	}
	out := []Raw{}
	for _, sub := range r.Subreddits {
		req, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/r/%s/new?limit=100&raw_json=1", api, url.PathEscape(sub)), nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		var listing struct {
			Data struct {
				Children []struct {
					Data struct {
						Name       string  `json:"name"`
						Title      string  `json:"title"`
						Selftext   string  `json:"selftext"`
						Author     string  `json:"author"`
						Flair      string  `json:"link_flair_text"`
						Permalink  string  `json:"permalink"`
						CreatedUTC float64 `json:"created_utc"`
					} `json:"data"`
				} `json:"children"`
			} `json:"data"`
		}
		if err := getJSON(ctx, r.client(), req, &listing); err != nil {
			return nil, fmt.Errorf("r/%s: %w", sub, err)
		}
		for _, c := range listing.Data.Children {
			d := c.Data
			posted := time.Unix(int64(d.CreatedUTC), 0).UTC()
			if !posted.After(since) {
				continue
			}
			budget, bt := ParseBudget(d.Title + " " + d.Selftext)
			out = append(out, Raw{Source: "reddit", ExternalID: d.Name, URL: "https://www.reddit.com" + d.Permalink, Title: d.Title,
				Description: d.Selftext, Client: "u/" + d.Author, Flair: d.Flair, Budget: budget, BudgetType: bt, PostedAt: &posted})
		}
	}
	return out, nil
}

// Freelancer searches active projects by niche keywords (Q-03 not answered: defaults in config).
type Freelancer struct {
	Token   string
	Queries []string
	HTTP    *http.Client
	APIURL  string
}

func (f Freelancer) Name() string { return "freelancer" }

func (f Freelancer) client() *http.Client {
	if f.HTTP != nil {
		return f.HTTP
	}
	return &http.Client{Timeout: 20 * time.Second}
}

func (f Freelancer) base() string {
	if f.APIURL != "" {
		return f.APIURL
	}
	return "https://www.freelancer.com/api/projects/0.1"
}

type flProject struct {
	ID          int64   `json:"id"`
	Title       string  `json:"title"`
	Description string  `json:"description"`
	Preview     string  `json:"preview_description"`
	SeoURL      string  `json:"seo_url"`
	OwnerID     int64   `json:"owner_id"`
	Type        string  `json:"type"` // fixed | hourly
	Status      string  `json:"status"`
	Submitted   float64 `json:"time_submitted"`
	Budget      struct {
		Minimum *float64 `json:"minimum"`
		Maximum *float64 `json:"maximum"`
	} `json:"budget"`
	Currency struct {
		ExchangeRate float64 `json:"exchange_rate"`
	} `json:"currency"`
}

type flUser struct {
	Username   string `json:"username"`
	Reputation struct {
		EntireHistory struct {
			Overall float64 `json:"overall"`
		} `json:"entire_history"`
		EarningsScore float64 `json:"earnings_score"`
	} `json:"employer_reputation"`
}

func (f Freelancer) Fetch(ctx context.Context, since time.Time) ([]Raw, error) {
	if f.Token == "" {
		return nil, ErrNoCredentials
	}
	seen := map[int64]bool{}
	out := []Raw{}
	for _, q := range f.Queries {
		v := url.Values{"query": {q}, "limit": {"50"}, "full_description": {"true"}, "user_details": {"true"},
			"user_employer_reputation": {"true"}, "from_time": {strconv.FormatInt(since.Unix(), 10)}}
		req, _ := http.NewRequest(http.MethodGet, f.base()+"/projects/active/?"+v.Encode(), nil)
		req.Header.Set("freelancer-oauth-v1", f.Token)
		var res struct {
			Result struct {
				Projects []flProject       `json:"projects"`
				Users    map[string]flUser `json:"users"`
			} `json:"result"`
		}
		if err := getJSON(ctx, f.client(), req, &res); err != nil {
			return nil, fmt.Errorf("query %q: %w", q, err)
		}
		for _, p := range res.Result.Projects {
			if seen[p.ID] {
				continue
			}
			seen[p.ID] = true
			out = append(out, f.toRaw(p, res.Result.Users[strconv.FormatInt(p.OwnerID, 10)]))
		}
	}
	return out, nil
}

func (f Freelancer) toRaw(p flProject, u flUser) Raw {
	rate := p.Currency.ExchangeRate
	if rate <= 0 {
		rate = 1
	}
	var budget *float64
	if b := p.Budget.Maximum; b != nil && *b > 0 {
		v := *b * rate
		budget = &v
	} else if b := p.Budget.Minimum; b != nil && *b > 0 {
		v := *b * rate
		budget = &v
	}
	bt := "fixed"
	if p.Type == "hourly" {
		bt = "hour"
	}
	desc := p.Description
	if desc == "" {
		desc = p.Preview
	}
	posted := time.Unix(int64(p.Submitted), 0).UTC()
	r := Raw{Source: "freelancer", ExternalID: strconv.FormatInt(p.ID, 10), URL: "https://www.freelancer.com/projects/" + p.SeoURL,
		Title: p.Title, Description: desc, Client: u.Username, Budget: budget, BudgetType: bt, PostedAt: &posted}
	if o := u.Reputation.EntireHistory.Overall; o > 0 {
		r.Rating = &o
	}
	return r
}

func (f Freelancer) StillOpen(ctx context.Context, id string) (bool, error) {
	if f.Token == "" {
		return true, nil
	}
	req, _ := http.NewRequest(http.MethodGet, f.base()+"/projects/"+url.PathEscape(id)+"/", nil)
	req.Header.Set("freelancer-oauth-v1", f.Token)
	var res struct {
		Result struct {
			Status         string `json:"status"`
			FrontendStatus string `json:"frontend_project_status"`
		} `json:"result"`
	}
	if err := getJSON(ctx, f.client(), req, &res); err != nil {
		return false, err
	}
	return res.Result.Status == "active" && (res.Result.FrontendStatus == "" || res.Result.FrontendStatus == "open"), nil
}

package lead

import (
	"slices"

	"github.com/sophat95/Video-editing-backend/internal/platform/config"
)

// SourcesFromConfig builds the configured sources in order. Freelancer comes before Reddit so that, for a
// job posted on both, the copy with a structured budget is the one kept.
func SourcesFromConfig(c config.Config) []Source {
	out := []Source{}
	for _, name := range c.LeadSources {
		switch name {
		case "fixture":
			for _, src := range []string{"freelancer", "reddit"} {
				out = append(out, Fixture{Source: src, Fail: slices.Contains(c.LeadFixtureFail, src)})
			}
		case "freelancer":
			out = append(out, Freelancer{Token: c.FreelancerToken, Queries: c.FreelancerQueries})
		case "reddit":
			out = append(out, Reddit{ClientID: c.RedditClientID, Secret: c.RedditSecret, Subreddits: c.RedditSubreddits})
		}
	}
	return out
}

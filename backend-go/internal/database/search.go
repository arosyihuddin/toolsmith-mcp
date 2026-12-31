package database

import (
	"context"
	"regexp"
	"strings"
)

type SearchHit struct {
	Kind    string  `json:"kind"`
	ID      string  `json:"id"`
	Title   string  `json:"title"`
	Snippet string  `json:"snippet"`
	Score   float64 `json:"score"`
	State   string  `json:"state"`
}

var searchWords = regexp.MustCompile(`[\p{L}\p{N}_]+`)

func FTSQuery(text string) string {
	words := searchWords.FindAllString(strings.ToLower(text), -1)
	seen := make(map[string]bool, len(words))
	terms := make([]string, 0, 12)
	for _, word := range words {
		if seen[word] {
			continue
		}
		seen[word] = true
		terms = append(terms, `"`+word+`"*`)
		if len(terms) == 12 {
			break
		}
	}
	return strings.Join(terms, " ")
}

func (s *Store) SearchProject(ctx context.Context, project, query string, kinds []string, limit int) ([]SearchHit, error) {
	match := FTSQuery(query)
	if match == "" || len(kinds) == 0 {
		return []SearchHit{}, nil
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 50 {
		limit = 50
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(kinds)), ",")
	args := []any{match, project}
	for _, kind := range kinds {
		args = append(args, kind)
	}
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, `SELECT kind,ref,state,title,
		snippet(project_search,-1,'«','»','…',24) AS snippet,
		bm25(project_search,0,0,0,0,4.0,1.0) AS score
		FROM project_search WHERE project_search MATCH ? AND project = ?
		AND kind IN (`+placeholders+`) ORDER BY score LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]SearchHit, 0)
	for rows.Next() {
		var hit SearchHit
		var score float64
		if err := rows.Scan(&hit.Kind, &hit.ID, &hit.State, &hit.Title, &hit.Snippet, &score); err != nil {
			return nil, err
		}
		titleRunes := []rune(hit.Title)
		if len(titleRunes) > 140 {
			hit.Title = strings.TrimSpace(string(titleRunes[:139])) + "…"
		}
		hit.Score = float64(int(-score*100+0.5)) / 100
		result = append(result, hit)
	}
	return result, rows.Err()
}

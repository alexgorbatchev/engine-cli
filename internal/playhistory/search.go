package playhistory

import (
	"context"
	"slices"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

func searchTerms(query string) []string {
	return strings.Fields(cases.Fold().String(norm.NFC.String(query)))
}

func filterSessions(ctx context.Context, history db.Querier, sessions []Session, terms []string) ([]Session, error) {
	if len(sessions) == 0 {
		return sessions, nil
	}
	fold := cases.Fold()
	matches := func(text string) bool {
		text = fold.String(norm.NFC.String(text))
		return !slices.ContainsFunc(terms, func(term string) bool { return !strings.Contains(text, term) })
	}
	matched := make(map[int64]bool)
	for _, session := range sessions {
		matched[session.ID] = session.IsTitled && matches(session.Title)
	}
	rows, err := history.QueryContext(ctx, `SELECT DISTINCT l.id, COALESCE(t.title, ''), COALESCE(t.artist, '')
		FROM Historylist l JOIN HistorylistEntity e ON e.listId = l.id JOIN Track t ON t.id = e.trackId
		WHERE l.isDeleted = 0 AND l.startTime IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var title, artist string
		if err := rows.Scan(&id, &title, &artist); err != nil {
			return nil, err
		}
		if !matched[id] && matches(title+" "+artist) {
			matched[id] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(sessions, func(session Session) bool { return !matched[session.ID] }), nil
}

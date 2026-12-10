package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"mime"
	"net/http"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/details"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/smartlist"
)

type getSmartlistParams struct {
	UUID     string `json:"uuid"`
	TimeZone string `json:"time_zone"`
}

func (s *Server) smartlistRuleOperations() []operation {
	return []operation{
		defineCollectionRead("smartlist.convert.preview", []string{"uuid"}, func(ctx context.Context, p smartlist.ConversionTarget) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) {
				return smartlist.PreviewConversion(ctx, d, s.config.LibraryDir, p)
			})
		}),
		define("smartlist.convert", true, []string{"uuid", "plan_token"}, func(ctx context.Context, p smartlist.ConversionOptions) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) {
				result, err := smartlist.Convert(ctx, d, s.config.LibraryDir, p)
				if err == nil {
					history.NameSmartlist(ctx, p.UUID)
				}
				return result, err
			})
		}),
		defineCollectionRead("smartlist.tracks", []string{"uuid"}, func(ctx context.Context, p getSmartlistParams) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) {
				ids, err := smartlist.MatchingIDs(ctx, d, p.UUID, s.config.LibraryDir)
				if err != nil {
					return nil, err
				}
				tracks, err := db.GetTracksByIDs(ctx, d, ids)
				if err != nil {
					return nil, err
				}
				all := make([]*db.Track, len(tracks))
				for i := range tracks {
					all[i] = &tracks[i]
				}
				history, err := s.playHistory(ctx, d)
				if err != nil {
					return nil, err
				}
				listed, err := details.Tracks(ctx, d, history, all...)
				if err != nil {
					return nil, err
				}
				s.attachQuality(listed...)
				return listed, nil
			})
		}),
		define("smartlist.catalog", false, nil, func(context.Context, emptyParams) (any, error) { return smartlist.RuleCatalog(), nil }),
		defineCollectionRead("smartlist.get", []string{"uuid"}, func(ctx context.Context, p getSmartlistParams) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) { return smartlist.Get(ctx, d, p.UUID, p.TimeZone) })
		}),
		define("smartlist.create", true, []string{"title", "match", "rules"}, func(ctx context.Context, p smartlist.CreateOptions) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) {
				id, err := smartlist.Create(ctx, d, p)
				if err != nil {
					return refusedRule(err), err
				}
				history.NameSmartlist(ctx, id)
				return map[string]string{"uuid": id}, nil
			})
		}),
		define("smartlist.update", true, []string{"uuid", "title", "revision", "match", "rules"}, func(ctx context.Context, p smartlist.UpdateOptions) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) {
				if err := smartlist.Update(ctx, d, p); err != nil {
					return refusedRule(err), err
				}
				history.NameSmartlist(ctx, p.UUID)
				return map[string]string{"uuid": p.UUID}, nil
			})
		}),
	}
}

// refusedRule is the result a refused write leaves on its failed job: the rule
// it was refused for, so clients can point at the field.
func refusedRule(err error) any {
	if refused := smartlist.InvalidRule(err); refused != nil {
		return map[string]*smartlist.RuleError{"invalid_rule": refused}
	}
	return nil
}

// smartlistPreview uses the request lifetime so a superseded editor draft
// stops waiting for the read barrier and does not create a background job.
func (s *Server) smartlistPreview(w http.ResponseWriter, r *http.Request) {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "invalid_content_type", "use application/json")
		return
	}
	raw, err := decodeRequest(http.MaxBytesReader(w, r.Body, maxRequestBytes))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "Provide one Smartlist preview document.")
		return
	}
	var opts smartlist.PreviewOptions
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&opts); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_parameters", "Check the Smartlist preview parameters.")
		return
	}
	result, err := history.ReadSmartlistSafe(r.Context(), s.config.LibraryDir, func(ctx context.Context) (any, error) {
		return s.withDatabase(ctx, true, func(d *sql.DB) (any, error) {
			return smartlist.Preview(ctx, d, s.config.LibraryDir, opts)
		})
	})
	if err != nil {
		switch code := progress.ErrorCode(err); code {
		case "smartlist_changed", "smartlist_rules_read_only", "smartlist_rules_unsupported":
			writeError(w, http.StatusConflict, code, "These rules cannot be previewed.")
		case "smartlist_not_found":
			writeError(w, http.StatusNotFound, code, "This Smartlist is no longer in the library.")
		case "smartlist_rules_invalid":
			writeError(w, http.StatusBadRequest, code, "Check the rules and try again.")
		default:
			writeCollectionReadError(w, err)
		}
		return
	}
	writeJSON(w, http.StatusOK, result)
}

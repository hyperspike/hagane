package server

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Hard column limits (docs/design/planning.md, "Hard column limits as
// built"). A board view's limit may be hard: then a person's or an
// agent's write that puts one more item in a column already at its limit
// is refused, 409 column_full. Only an item entering a column is checked
// (added to the project, given the column's value, or restored), so
// moving within a column or out of it always goes through, and a limit
// set below a column's count only stops more coming in. Workflows
// (item_added, item_closed, pull_merged, item_reopened, auto_add) and
// imports write in the database and aren't refused: they record what
// happened elsewhere, and the column shows over its limit, as a soft one
// does.

// hardLimits are, by field, the columns some board view holds to a hard
// limit, with the least such limit: the live ones only (liveColumns), so
// a view whose board is of another field now holds nothing.
func hardLimits(fields []db.ProjectField, views []db.ProjectView) map[uuid.UUID]map[string]int {
	out := map[uuid.UUID]map[string]int{}
	for _, v := range views {
		if v.Layout != string(api.ViewBoard) {
			continue
		}
		f := boardField(fields, v.ColumnField)
		if f == nil {
			continue
		}
		lims, _ := liveColumns(fields, v)
		for k, l := range lims {
			if !l.Hard {
				continue
			}
			if out[f.ID] == nil {
				out[f.ID] = map[string]int{}
			}
			if n, ok := out[f.ID][k]; !ok || l.Limit < n {
				out[f.ID][k] = l.Limit
			}
		}
	}
	return out
}

// columnName is how a column is named to a person: its option's name, its
// iteration's title, or "No <field>".
func columnName(f db.ProjectField, col string) string {
	if col == noneColumn {
		return "No " + f.Name
	}
	for _, o := range projectOptions(f) {
		if o.ID.String() == col {
			return o.Name
		}
	}
	for _, it := range iterationsOf(f) {
		if it.ID.String() == col {
			return it.Title
		}
	}
	return col
}

// columnsRoom refuses, 409 column_full, a write that put item it in a
// column at its hard limit. entered are the fields whose column the item
// came into (its values set or cleared); nil is every field (the item is
// new to the board, or restored). It runs last in the write, as the
// values stand: each field's count takes a lock on the field's columns,
// in the fields' id order, held to the commit, so of two writes racing
// for a column's last place the second counts the first and is refused.
func (s *Server) columnsRoom(ctx context.Context, j project, fields []db.ProjectField, it db.ProjectItem, entered []uuid.UUID) error {
	if it.ArchivedAt != nil {
		return nil
	}
	views, err := q(ctx).ListProjectViews(ctx, j.ID)
	if err != nil {
		return internalError(err)
	}
	hard := hardLimits(fields, views)
	if len(hard) == 0 {
		return nil
	}
	ids := []uuid.UUID{}
	for id := range hard {
		if entered == nil || slices.Contains(entered, id) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	vals, err := q(ctx).ProjectItemValues(ctx, []uuid.UUID{it.ID})
	if err != nil {
		return internalError(err)
	}
	for _, id := range ids {
		col := noneColumn
		for _, v := range vals {
			if v.FieldID != id {
				continue
			}
			if v.OptionID != nil {
				col = v.OptionID.String()
			} else if v.IterationID != nil {
				col = v.IterationID.String()
			}
		}
		limit, ok := hard[id][col]
		if !ok {
			continue
		}
		n, err := q(ctx).CountProjectColumn(ctx, db.CountProjectColumnParams{ProjectID: j.ID, FieldID: id, Col: col})
		if err != nil {
			return internalError(err)
		}
		if n > int64(limit) {
			i := slices.IndexFunc(fields, func(f db.ProjectField) bool { return f.ID == id })
			name := col
			if i >= 0 {
				name = columnName(fields[i], col)
			}
			return problem(http.StatusConflict, "column_full",
				"The column "+name+" is full: its limit of "+strconv.Itoa(limit)+" is hard, so it takes no more items.")
		}
	}
	return nil
}

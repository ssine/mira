package views

import (
	"context"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
)

// A turn's end-to-end output rate is its reported output tokens divided by the
// time the turn spent outside tool execution: model requests including their
// queueing, retries and hidden reasoning. History cannot separate those, and
// waiting for the model is part of what the user experiences.
//
// Tool intervals come from the conversation index, the same evidence the
// timeline draws. The rate is a display projection; when the index or the
// usage of a turn is incomplete the rate is omitted, never guessed.

const turnRateCatchUpBudget = time.Second

// turnRateReasons mark turns whose request usage is not fully known.
var turnRateReasons = []string{"invalid_usage", "missing_request_usage", "inconsistent_usage"}

// activeMillis returns the part of [start,end] not covered by any interval.
func activeMillis(start, end int64, intervals [][2]int64) int64 {
	sort.Slice(intervals, func(left, right int) bool { return intervals[left][0] < intervals[right][0] })
	covered, cursor := int64(0), start
	for _, interval := range intervals {
		from, to := max(interval[0], cursor), min(interval[1], end)
		if to > from {
			covered += to - from
			cursor = to
		}
	}
	return end - start - covered
}

// codexTurnActiveMillis derives, for each finished turn in records, the time
// not spent waiting for a tool result.
func codexTurnActiveMillis(records []outlineRecord) map[string]int64 {
	turns, tools, _ := codexTimelineLane(records)
	intervals := map[string][][2]int64{}
	for _, tool := range tools {
		if tool.TurnID != "" && tool.End > tool.Start {
			intervals[tool.TurnID] = append(intervals[tool.TurnID], [2]int64{tool.Start, tool.End})
		}
	}
	result := map[string]int64{}
	for _, turn := range turns {
		if turn.Open || turn.End <= turn.Start {
			continue
		}
		if active := activeMillis(turn.Start, turn.End, intervals[turn.ID]); active > 0 {
			result[turn.ID] = active
		}
	}
	return result
}

// loadTurnRecords reads the index records of the wanted turns: from the first
// record of the earliest one through the last record before the next turn
// that is not wanted. ok is false when the index does not cover them.
func (service *Service) loadTurnRecords(ctx context.Context, storeID string, thread Thread, wanted map[string]bool) (records []outlineRecord, ok bool, err error) {
	err = pgx.BeginTxFunc(ctx, service.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var indexed int64
		if err := tx.QueryRow(ctx, `SELECT indexed_count FROM mira_conversation_index_state
		  WHERE store_id=$1 AND thread_id=$2 AND generation=$3 AND projector_version=$4`,
			storeID, thread.ThreadID, thread.Generation, ConversationIndexVersion).Scan(&indexed); err != nil {
			if err == pgx.ErrNoRows {
				return nil
			}
			return err
		}
		rows, err := tx.Query(ctx, `SELECT item_seq,record FROM mira_conversation_records
		  WHERE store_id=$1 AND thread_id=$2 AND generation=$3 AND item_seq<=$4
		    AND kind IN ('turn_context','event_msg:task_started','event_msg:turn_started') ORDER BY item_seq`,
			storeID, thread.ThreadID, thread.Generation, indexed)
		if err != nil {
			return err
		}
		from, through, last := int64(0), indexed, false
		for rows.Next() {
			var sequence int64
			var raw []byte
			if err := rows.Scan(&sequence, &raw); err != nil {
				rows.Close()
				return err
			}
			record, err := decodeObject(raw)
			if err != nil {
				continue
			}
			inside := wanted[stringValue(object(record["payload"])["turn_id"])]
			if inside && from == 0 {
				from = sequence
			}
			if inside {
				through = indexed
			} else if last {
				through = sequence - 1
			}
			last = inside
		}
		rows.Close()
		if err := rows.Err(); err != nil || from == 0 {
			return err
		}
		rows, err = tx.Query(ctx, `SELECT item_seq,recorded_at,record FROM mira_conversation_records
		  WHERE store_id=$1 AND thread_id=$2 AND generation=$3 AND item_seq>=$4 AND item_seq<=$5 ORDER BY item_seq`,
			storeID, thread.ThreadID, thread.Generation, from, through)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var sequence int64
			var recordedAt *time.Time
			var raw []byte
			if err := rows.Scan(&sequence, &recordedAt, &raw); err != nil {
				return err
			}
			record, err := decodeObject(raw)
			if err != nil {
				return err
			}
			records = append(records, outlineRecord{sequence, record, recordedAt})
		}
		ok = true
		return rows.Err()
	})
	return records, ok && err == nil, err
}

// attachOutputRates adds outputRate {outputTokens, activeMs} to the estimates
// of finished turns. It never fails a cost read: the rate is optional.
func (service *Service) attachOutputRates(ctx context.Context, storeID string, thread Thread, estimates map[string]map[string]any, projections ...*CostProjection) {
	tokens := map[string]int64{}
	wanted := map[string]bool{}
	for id := range estimates {
		for _, projection := range projections {
			if projection == nil {
				continue
			}
			turn := projection.turns[id]
			if turn == nil || turn.outputTokens <= 0 {
				continue
			}
			complete := true
			for _, reason := range turn.reasons {
				complete = complete && !includes(turnRateReasons, reason)
			}
			if complete {
				tokens[id], wanted[id] = turn.outputTokens, true
			}
		}
	}
	if len(wanted) == 0 {
		return
	}
	if _, err := service.IndexCodexThread(ctx, storeID, thread.ThreadID, time.Now().Add(turnRateCatchUpBudget)); err != nil {
		return
	}
	records, ok, err := service.loadTurnRecords(ctx, storeID, thread, wanted)
	if err != nil || !ok {
		return
	}
	for id, active := range codexTurnActiveMillis(records) {
		if wanted[id] {
			estimates[id]["outputRate"] = map[string]any{"outputTokens": tokens[id], "activeMs": active}
		}
	}
}

package store

import "context"

func (s *Store) OccurrencesPerStatus(ctx context.Context) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT status, SUM(occurrence_count) FROM runs GROUP BY status`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	occurrences := map[string]int64{}
	for rows.Next() {
		var status string
		var count int64
		if err := rows.Scan(&status, &count); err != nil {
			return nil, err
		}
		occurrences[status] = count
	}
	return occurrences, rows.Err()
}

func (s *Store) CountSchedules(ctx context.Context) (active, paused int64, err error) {
	err = s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FILTER (WHERE paused = 0), COUNT(*) FILTER (WHERE paused = 1)
		 FROM schedules WHERE deleted_at IS NULL`).Scan(&active, &paused)
	return active, paused, err
}

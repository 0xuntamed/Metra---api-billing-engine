package aggregate

// FailAfterUpsert makes the next batches fail after writing rollups and
// before moving the cursor, as a crash would. Tests only.
func (w *Worker) FailAfterUpsert(f func() error) { w.failAfterUpsert = f }

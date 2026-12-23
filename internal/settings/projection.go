package settings

func ProjectPolicy(p Policy, canReview bool) map[string]any {
	cursorIdle := p.Presence.CursorIdleTimeout
	if cursorIdle == 0 {
		cursorIdle = defaultCursorIdleTimeout // Saved policies can predate cursor expiry.
	}
	result := map[string]any{
		"settings_schema_version": p.SchemaVersion,
		"settings_revision":       1,
		"policy_id":               p.PolicyID,
		"protocol_version":        1,
		"changes_format":          "codemirror.changeset.v1",
		"default_language":        p.DefaultLanguage,
		"allowed_languages":       p.AllowedLanguages,
		"sync": map[string]any{
			"batch_interval_ms": p.Sync.BatchInterval.Milliseconds(), "max_batch_updates": p.Sync.MaxBatchUpdates,
			"max_batch_bytes": p.Sync.MaxBatchBytes, "pending_warning_ms": p.Sync.PendingWarning.Milliseconds(),
		},
		"limits": map[string]int{
			"max_document_bytes": p.MaxDocumentBytes, "max_participants": p.MaxParticipants,
			"max_selections_per_client": p.MaxSelectionsPerClient,
		},
		"presence": map[string]int64{
			"update_interval_ms":     p.Presence.UpdateInterval.Milliseconds(),
			"heartbeat_interval_ms":  p.Presence.HeartbeatInterval.Milliseconds(),
			"ttl_ms":                 p.Presence.TTL.Milliseconds(),
			"cursor_idle_timeout_ms": cursorIdle.Milliseconds(),
		},
	}
	if p.CodeExecution != nil {
		result["code_execution"] = p.CodeExecution.project()
	}
	if canReview {
		refresh := p.History.RefreshInterval
		if refresh == 0 {
			refresh = defaultHistoryRefreshInterval // Saved policies can predate configurable refresh.
		}
		result["history"] = map[string]int64{
			"refresh_interval_ms":      refresh.Milliseconds(),
			"snapshot_every_revisions": int64(p.History.SnapshotEveryRevisions),
			"group_pause_ms":           p.History.GroupPause.Milliseconds(),
			"group_max_age_ms":         p.History.GroupMaxAge.Milliseconds(),
		}
		a := p.Analytics.WithTimelineDefaults()
		result["analytics"] = map[string]any{
			"edits_bucket_seconds":        a.EditsBucketSeconds,
			"timeline_minor_tick_seconds": a.TimelineMinorTickSeconds,
			"timeline_major_tick_seconds": a.TimelineMajorTickSeconds,
			"version":                     p.Analytics.Version, "large_addition_chars": p.Analytics.LargeAdditionChars,
			"large_paste_chars": p.Analytics.LargePasteChars, "rapid_input_chars": p.Analytics.RapidInputChars,
			"rapid_input_window_ms": p.Analytics.RapidInputWindow.Milliseconds(),
			"large_deletion_ratio":  p.Analytics.LargeDeletionRatio, "inactivity_ms": p.Analytics.Inactivity.Milliseconds(),
		}
	}
	return result
}

package main

import "github.com/asheshgoplani/agent-deck/internal/session"

// newRestartAllSweep builds the sweep that restartAllSessions runs its
// restarts through. A var so tests can see which boots the sweep judges.
var newRestartAllSweep = session.NewBootSweep

func restartAllSessionRecords(results map[string]map[string]interface{}, attempts []session.BootAttempt) []map[string]interface{} {
	ordered := make([]map[string]interface{}, 0, len(attempts))
	for _, attempt := range attempts {
		result := results[attempt.InstanceID]
		if result == nil {
			result = map[string]interface{}{"id": attempt.InstanceID, "title": attempt.Title}
		}
		if attempt.Skipped {
			result["success"] = true
			result["skipped"] = true
			result["reason"] = attempt.SkipReason
		}
		if attempt.AuthDeath {
			result["auth_death"] = true
		}
		ordered = append(ordered, result)
	}
	return ordered
}

func restartAllSessionsJSONPayload(total int, sweepResult session.BootSweepResult, sessions []map[string]interface{}) map[string]interface{} {
	return map[string]interface{}{
		"success":      restartAllSessionsExitCode(sweepResult) == 0,
		"total":        total,
		"restarted":    sweepResult.Booted,
		"failed":       sweepResult.Failed,
		"skipped_auth": sweepResult.SkippedHeld,
		"auth_deaths":  sweepResult.AuthDeaths,
		"abandoned":    sweepResult.Abandoned,
		"auth_tripped": sweepResult.Tripped,
		"trip_message": sweepResult.TripMessage,
		"sessions":     sessions,
	}
}

// withProcessAccountMismatches counts n restarts whose new Claude process runs
// on another account as failed, not restarted, as core's restart --all does.
// The sweep booted and judged them like any restart, and they are left
// running; only their rows fail.
func withProcessAccountMismatches(sweepResult session.BootSweepResult, n int) session.BootSweepResult {
	sweepResult.Booted -= n
	sweepResult.Failed += n
	return sweepResult
}

func restartAllSessionsExitCode(sweepResult session.BootSweepResult) int {
	if sweepResult.Failed > 0 || sweepResult.Tripped {
		return 1
	}
	return 0
}

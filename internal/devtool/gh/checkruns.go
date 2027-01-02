package gh

import (
	"context"
	"fmt"
)

const checkRunsPageSize = 100

// CheckRun is one GitHub check run returned for a commit.
type CheckRun struct {
	ID          int64   `json:"id"`
	Name        string  `json:"name"`
	Status      string  `json:"status"`
	Conclusion  string  `json:"conclusion"`
	StartedAt   *string `json:"started_at"`
	CompletedAt *string `json:"completed_at"`
	App         struct {
		ID   int64  `json:"id"`
		Slug string `json:"slug"`
	} `json:"app"`
	Output struct {
		Title string `json:"title"`
	} `json:"output"`
}

// CheckRuns reads a commit's CodeRabbit check runs, paging and deduplicating by ID.
func CheckRuns(ctx context.Context, runner Runner, commit string) ([]CheckRun, error) {
	return readCheckRuns(ctx, runner, func(page int) string {
		return fmt.Sprintf(
			"repos/{owner}/{repo}/commits/%s/check-runs?check_name=CodeRabbit&filter=all&per_page=%d&page=%d",
			commit,
			checkRunsPageSize,
			page,
		)
	})
}

// CommitCheckRuns reads all check runs for a commit, paging and deduplicating
// by ID.
func CommitCheckRuns(ctx context.Context, runner Runner, commit string) ([]CheckRun, error) {
	return readCheckRuns(ctx, runner, func(page int) string {
		return fmt.Sprintf(
			"repos/{owner}/{repo}/commits/%s/check-runs?filter=all&per_page=%d&page=%d",
			commit,
			checkRunsPageSize,
			page,
		)
	})
}

func readCheckRuns(
	ctx context.Context,
	runner Runner,
	pathForPage func(page int) string,
) ([]CheckRun, error) {
	seen := map[int64]bool{}
	runs := make([]CheckRun, 0)
	for page := 1; ; page++ {
		var payload struct {
			TotalCount int        `json:"total_count"`
			CheckRuns  []CheckRun `json:"check_runs"`
		}
		if err := RunJSON(ctx, runner, &payload, apiCommand, pathForPage(page)); err != nil {
			return nil, err
		}
		for _, run := range payload.CheckRuns {
			if seen[run.ID] {
				continue
			}
			seen[run.ID] = true
			runs = append(runs, run)
		}
		if len(payload.CheckRuns) < checkRunsPageSize ||
			len(runs) >= payload.TotalCount {
			return runs, nil
		}
	}
}

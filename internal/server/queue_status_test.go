package server

import "testing"

// TestQueueStatus: a candidate's merge_group job answers for the job of
// the same name that gated the pull request, whatever event that ran for.
func TestQueueStatus(t *testing.T) {
	t.Parallel()
	on := map[string]string{"CI / test (merge_group)": "success", "Lint / go (push)": "failure", "ci": "pending"}
	for context, want := range map[string]string{
		"CI / test (pull_request)": "success", "CI / test (pull_request_target)": "success", "CI / test (push)": "success",
		"CI / test (merge_group)": "success", "CI / test (schedule)": "", "CI / other (push)": "",
		"Lint / go (push)": "failure", "ci": "pending",
	} {
		if got := queueStatus(on, context); got != want {
			t.Errorf("%s is %q, want %q", context, got, want)
		}
	}
}

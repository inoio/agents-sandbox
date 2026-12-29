package prreview

type stateActor struct {
	Login string `json:"login"`
}

type stateReviewCommit struct {
	OID string `json:"oid"`
}

type stateReview struct {
	Author      stateActor        `json:"author"`
	State       string            `json:"state"`
	Body        string            `json:"body"`
	Commit      stateReviewCommit `json:"commit"`
	SubmittedAt string            `json:"submittedAt"`
}

type stateCheck struct {
	Name   string `json:"name"`
	Bucket string `json:"bucket"`
}

type stateThreadComment struct {
	Author stateActor `json:"author"`
	Body   string     `json:"body"`
}

type stateThread struct {
	ID         string `json:"id"`
	IsResolved bool   `json:"isResolved"`
	Path       string `json:"path"`
	Line       int    `json:"line"`
	Comments   struct {
		Nodes []stateThreadComment `json:"nodes"`
	} `json:"comments"`
}

type stateUnresolvedThread struct {
	ID     string `json:"id"`
	Path   string `json:"path"`
	Line   int    `json:"line"`
	Title  string `json:"title"`
	Author string `json:"author"`
}

type stateQueue struct {
	InQueue  bool    `json:"in_queue"`
	Position *int    `json:"position"`
	State    *string `json:"state"`
}

type stateStack struct {
	Number   int  `json:"number"`
	Size     int  `json:"size"`
	Position *int `json:"position"`
}

// statePull is one entry in the snapshot's pulls array.
type statePull struct {
	Number                int                     `json:"number"`
	Title                 string                  `json:"title"`
	State                 string                  `json:"state"`
	HeadRefOid            string                  `json:"headRefOid"`
	ReviewDecision        string                  `json:"reviewDecision"`
	Gate                  *string                 `json:"gate"`
	Mergeable             *string                 `json:"mergeable"`
	MergeStateStatus      *string                 `json:"mergeStateStatus"`
	MergeState            string                  `json:"merge_state"`
	BaseRefName           string                  `json:"baseRefName"`
	HeadRefName           string                  `json:"headRefName"`
	Checks                []stateCheck            `json:"checks"`
	ReviewBody            *reviewBody             `json:"review_body"`
	UnresolvedThreadCount int                     `json:"unresolved_thread_count"`
	UnresolvedThreads     []stateUnresolvedThread `json:"unresolved_threads"`
	Queue                 stateQueue              `json:"queue"`
	Stack                 *stateStack             `json:"stack"`
}

type stateSnapshot struct {
	GeneratedAt string      `json:"generated_at"`
	Pulls       []statePull `json:"pulls"`
}

type graphQLPageInfo struct {
	HasPreviousPage bool   `json:"hasPreviousPage"`
	StartCursor     string `json:"startCursor"`
	HasNextPage     bool   `json:"hasNextPage"`
	EndCursor       string `json:"endCursor"`
}

type graphQLReviewConnection struct {
	PageInfo graphQLPageInfo `json:"pageInfo"`
	Nodes    []stateReview   `json:"nodes"`
}

type graphQLPullRequest struct {
	Number           int     `json:"number"`
	Title            string  `json:"title"`
	State            string  `json:"state"`
	HeadRefOid       string  `json:"headRefOid"`
	ReviewDecision   *string `json:"reviewDecision"`
	Mergeable        *string `json:"mergeable"`
	MergeStateStatus *string `json:"mergeStateStatus"`
	BaseRefName      string  `json:"baseRefName"`
	HeadRefName      string  `json:"headRefName"`
	IsInMergeQueue   bool    `json:"isInMergeQueue"`
	MergeQueueEntry  *struct {
		Position *int    `json:"position"`
		State    *string `json:"state"`
	} `json:"mergeQueueEntry"`
	Stack *struct {
		Number int `json:"number"`
		Size   int `json:"size"`
	} `json:"stack"`
	StackEntry *struct {
		Position *int `json:"position"`
	} `json:"stackEntry"`
	Reviews graphQLReviewConnection `json:"reviews"`
}

type metaResponse struct {
	Data struct {
		Repository struct {
			PullRequest graphQLPullRequest `json:"pullRequest"`
		} `json:"repository"`
	} `json:"data"`
}

type olderReviewsResponse struct {
	Data struct {
		Repository struct {
			PullRequest struct {
				Reviews graphQLReviewConnection `json:"reviews"`
			} `json:"pullRequest"`
		} `json:"repository"`
	} `json:"data"`
}

type checkNode struct {
	Typename   string `json:"__typename"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	Context    string `json:"context"`
	State      string `json:"state"`
}

type checksResponse struct {
	Data struct {
		Repository struct {
			PullRequest struct {
				StatusCheckRollup struct {
					Contexts struct {
						PageInfo graphQLPageInfo `json:"pageInfo"`
						Nodes    []checkNode     `json:"nodes"`
					} `json:"contexts"`
				} `json:"statusCheckRollup"`
			} `json:"pullRequest"`
		} `json:"repository"`
	} `json:"data"`
}

type threadsResponse struct {
	Data struct {
		Repository struct {
			PullRequest struct {
				ReviewThreads struct {
					PageInfo graphQLPageInfo `json:"pageInfo"`
					Nodes    []stateThread   `json:"nodes"`
				} `json:"reviewThreads"`
			} `json:"pullRequest"`
		} `json:"repository"`
	} `json:"data"`
}

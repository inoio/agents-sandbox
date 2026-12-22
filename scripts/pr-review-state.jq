def needs_attention:
  ([.checks[] | select(.bucket != "pass" and .bucket != "skipping")] | length) > 0
  or (.reviewDecision != "NONE" and .reviewDecision != "APPROVED")
  or (.merge_state == "DIRTY" or .merge_state == "BLOCKED" or .merge_state == "CONFLICTING")
  or .unresolved_thread_count > 0
  or (.review_body != null
      and (((.review_body.findings // []) | length) > 0
        or ((.review_body.failed_pre_merge_checks // []) | length) > 0))
  or (.queue.in_queue and .queue.state == "UNMERGEABLE")
  or ((.gate // "") | startswith("fail"))
  or .gate == "error";

def review_body_summary:
  if .review_body == null then "-"
  else
    ([ (if ((.review_body.findings // []) | length) > 0
        then "findings=\(.review_body.findings | length)" else empty end),
       (if ((.review_body.failed_pre_merge_checks // []) | length) > 0
        then "premerge=\(.review_body.failed_pre_merge_checks | join(","))" else empty end) ]
     | if length == 0 then "body" else join(";") end)
  end;

def check_summary:
  ([.checks[] | select(.bucket == "pass" or .bucket == "skipping")] | length) as $ok
  | ([.checks[] | select(.bucket == "fail") | .name] | join(",")) as $fail
  | ([.checks[] | select(.bucket == "pending") | .name] | join(",")) as $pending
  | ([.checks[] | select(.bucket == "unknown") | .name] | join(",")) as $unknown
  | (["ok=\($ok)/\(.checks | length)"]
     + (if $fail != "" then ["fail=\($fail)"] else [] end)
     + (if $pending != "" then ["pending=\($pending)"] else [] end)
     + (if $unknown != "" then ["unknown=\($unknown)"] else [] end))
  | join(" ");

"PR\tHEAD\tDECISION\tGATE\tMERGE\tCHECKS\tBODY\tUNRESOLVED\tQUEUE\tSTACK",
(.pulls[]
 | select(($attention == 0) or needs_attention)
 | [ (.number | tostring),
     (.headRefOid[0:12]),
     .reviewDecision,
     (.gate // "-"),
     .merge_state,
     check_summary,
     review_body_summary,
     (.unresolved_thread_count | tostring),
     (if .queue.in_queue
      then "queued \(.queue.position // "?")/\(.queue.state // "?")"
      else "not-queued" end),
     (if .stack
      then "stack #\(.stack.number) \(.stack.position)/\(.stack.size)"
      else "-" end)
   ] | @tsv),
"checks: the full statusCheckRollup set; attention flags any check not pass/skipping; scripts/enqueue-pr.sh is the merge preflight",
"body: CodeRabbit review or reviewed summary comment (at-head review, at-head summary, then older); findings and failed pre-merge checks are in snapshot review_body",
"gate: scripts/pr-review-gate.sh at that PR's head, read for named PRs only; a discovered row shows -",
(if $attention == 1 then
   "attention: \(.pulls | map(select(needs_attention)) | length) of \(.pulls | length) pull requests"
 else empty end)

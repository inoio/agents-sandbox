# Recognition of CodeRabbit's generated summary issue comments. Markers and
# notices count only as standalone lines outside fenced code blocks and not
# blockquoted, so a summary that quotes them in prose or code does not become a
# record or notice.

def coderabbit_unquoted_lines:
  split("\n")
  | reduce .[] as $line ({fence: "", lines: []};
      .fence as $fence
      | ($line | gsub("^\\s+|\\s+$"; "")) as $trimmed
      | if $fence != "" then
          if ($trimmed | test("^" + $fence + "[[:space:]]*$")) then .fence = ""
          else .
          end
        elif ($trimmed | startswith("```")) then .fence = "```"
        elif ($trimmed | startswith("~~~")) then .fence = "~~~"
        else .lines += [$line]
        end
    )
  | .lines;

def coderabbit_summary_marker:
  coderabbit_unquoted_lines
  | any(.[];
      test("^<!--\\s*This is an auto-generated comment: summarize by coderabbit\\.ai\\s*-->$"));

def coderabbit_rate_limit_notice:
  coderabbit_unquoted_lines
  | any(.[];
      test("^<!--\\s*This is an auto-generated comment: rate limited by coderabbit\\.ai\\s*-->$")
      or test("^>\\s*##\\s+Review limit reached\\s*$"));

# Lines inside CodeRabbit's risk block. A reviewed coverage marker counts only
# there: an active skip notice has no risk block, while a summary edited in
# place after an earlier review retains one beneath the closed skip section.
def coderabbit_risk_lines:
  reduce (coderabbit_unquoted_lines[]) as $line ({inside: false, lines: []};
      if ($line | test("^<!--\\s*final_review_risk_start\\s*-->$")) then
        .inside = true
      elif ($line | test("^<!--\\s*final_review_risk_end\\s*-->$")) then
        .inside = false
      elif .inside then
        .lines += [$line]
      else .
      end
    )
  | .lines;

# A rate-limit notice always disqualifies. Skip notices and other active notices
# have no reviewed coverage marker inside the risk block, so they yield none.
def coderabbit_summary_commit:
  . as $body
  | if (($body | coderabbit_summary_marker) and (($body | coderabbit_rate_limit_notice) | not)) then
      [ $body | coderabbit_risk_lines[]
        | select(test("^<!--\\s*final_review_risk_coverage:\\s*\\{[^}]*\\}\\s*-->$"))
        | capture("^<!--\\s*final_review_risk_coverage:\\s*(?<coverage>\\{[^}]*\\})\\s*-->$").coverage
        | (try fromjson catch null)
        | select(. != null)
        | select((.kind // "") == "reviewed")
        | (.coveredCommitId // "")
        | select(test("^[0-9a-f]{40}$"))
      ] | .[-1] // null
    else null
    end;

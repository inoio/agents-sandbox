# Recognition of CodeRabbit's generated summary issue comments. Markers and
# notices count only as standalone lines outside fenced code blocks, so a
# summary that quotes them in prose or code does not become a record or notice.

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

def coderabbit_notice:
  coderabbit_unquoted_lines
  | any(.[];
      test("^<!--\\s*This is an auto-generated comment: (rate limited|skip review) by coderabbit\\.ai\\s*-->$")
      or test("^>\\s*##\\s+(Review limit reached|Review skipped)\\s*$")
      or test("^>\\s*(?:#{1,6}\\s*)?(?:\\*\\*)?Too many files!(?:\\*\\*)?(?:\\s|$)"));

def coderabbit_summary_commit:
  . as $body
  | if (($body | test("summarize by coderabbit\\.ai")) and (($body | coderabbit_notice) | not)) then
      [ $body | coderabbit_unquoted_lines[]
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

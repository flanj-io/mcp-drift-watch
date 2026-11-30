# Contributing to MCP drift watch

Thanks for your interest. Code is licensed under [Apache-2.0](LICENSE) and the derived data under
[CC BY 4.0](LICENSE-DATA); contributions are accepted under the same terms.

## Proposing a server

Use the [submission form](https://github.com/flanj-io/mcp-drift-watch/issues/new?template=server-submission.yml),
not a pull request. The probe and the curation checks run on the issue, and a maintainer reviews the
proposal against the curation rules in the README.

## Ground rules

- **The record is append-only.** Never edit or delete files under `snapshots/`, `data/status/` or
  `data/changes.jsonl` by hand; the dated history is the dataset's provenance.
- **Nothing sensitive in a commit.** Credentials live only in Actions secrets. Response bodies and error
  bodies never reach a commit, a comment or the site.
- **Classification belongs to the classifier.** This repository does not re-implement a classification
  rule; changes to what counts as breaking or wording go to the classifier, not here.
- **No silent denominators.** A number on the site or in `REPORT.md` is published with what it was
  counted over.
- **Selection never looks at `outputSchema`.** Choosing servers by it would bias the headline coverage
  figure.

## Workflow

1. Branch and write a failing test first.
2. Run the checks:

   ```bash
   go test ./...
   (cd classify && go test ./...)
   go vet ./...
   gofmt -l .
   ```

   If you changed a workflow, also run `actionlint`.
3. Sign off your commits (`git commit -s`) and open a pull request that explains why the change is
   needed and how you verified it.

Please follow the [code of conduct](CODE_OF_CONDUCT.md).

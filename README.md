# Orein

Orein is an experimental coding-agent harness written in Go. It runs against a trusted local Git fixture, records tool actions and results, and verifies proposed patches in a fresh checkout. You inspect the diff and explicitly apply the verified patch to the original checkout.

![Terminal demo of Orein verifying a scripted one-line patch, showing the diff from 1 to 0, rejecting a wrong digest, then applying the reviewed patch as an unstaged change.](docs/demo/terminal.png)

This is real Orein CLI output from an offline run. The [scripted model fixture](docs/demo/retry-counter.json) supplies a predetermined edit. Orein performs the edit, the Git operations, and the shell verification locally. The JSONL trace goes to `trace.jsonl`.

## First run

Use Go 1.25 or newer, Git, and Bash on macOS or Linux. Cloning requires network access. The demo itself runs offline and needs no API key.

```sh
git clone https://github.com/owenHochwald/orein.git
cd orein
```

Build the CLI and seed a throwaway Git repository. Run the following from the Orein checkout. It leaves your shell in the demo directory.

```sh
demo=$(mktemp -d "${TMPDIR:-/tmp}/orein-demo.XXXXXX")
go build -o "$demo/orein" ./cmd/orein
cp docs/demo/retry-counter.json "$demo/"
cd "$demo"

git init -q --template= fixture
printf '1\n' > fixture/counter.txt
git -C fixture add counter.txt
git -C fixture -c core.hooksPath=/dev/null -c commit.gpgsign=false \
  -c user.name=Demo -c user.email=demo@example.invalid commit -qm 'Seed counter'
```

Run the script and inspect the patch. Expect exit **0** from `run` and `inspect`, `"verified":true` in the inspection JSON, and a one-line diff from `1` to `0`. The fixture still contains `1` at this point.

```sh
./orein run --script retry-counter.json --trusted-fixture fixture \
  --candidate --file-tools --check 'test "$(cat counter.txt)" = 0' \
  --journal run.jsonl > trace.jsonl
./orein inspect run.jsonl
./orein inspect --patch run.jsonl
```

Try the digest gate. This command exits **1** and leaves the fixture unchanged.

```sh
./orein apply --repo fixture --digest wrong run.jsonl
```

After reviewing the diff, replace `PASTE_DIGEST_HERE` with the full top-level `digest` from `inspect`. Expect exit **0** and an unstaged edit to `counter.txt`.

```sh
./orein apply --repo fixture --digest PASTE_DIGEST_HERE run.jsonl
git -C fixture status --short
```

For `run`, exit **2** can indicate a finished proposal without verification, and **3** indicates a failed check. The [CLI guide](docs/cli.md#exit-codes) covers all run outcomes and journal recovery.

## Capabilities and limits

- **Run and review.** Scripted runs can use opt-in rooted file tools. Model-proposed Bash requires approval in a foreground terminal for each exact command and directory. A worktree is a separate checkout. Commands retain your filesystem and network access, so use trusted synthetic repositories and commands.
- **Inspect and recover.** `inspect` reads the saved journal and exports candidate patches. `resume` reports where the run stopped and flags uncertain actions for manual inspection. Apply requires successful verification, the reviewed digest, and the clean original checkout at the recorded commit.
- **Experiment offline.** `orein eval` scores built-in fixtures with independent checks. The scripted trials exercise harness behavior under controlled inputs. Live model quality is outside their scope. An opt-in OpenAI adapter is available for synthetic inputs. See the [evaluation fixtures](eval/README.md), [experiment results](docs/experiments.md), and [CLI guide](docs/cli.md).

## Project resources

Read the [specification](docs/spec.md) and [design decisions](docs/decisions.md) for the harness contracts. To contribute, see the [contributor instructions](AGENTS.md) and [development workflow](docs/development.md), then run `make check` with Go, Git, Bash, and Make.

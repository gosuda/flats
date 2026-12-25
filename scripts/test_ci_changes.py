"""Exercise CI selection against real Git merge trees and Windows packages."""

import os
import re
import subprocess
import sys
import tempfile
import unittest
from collections.abc import Generator, Mapping
from contextlib import contextmanager
from dataclasses import dataclass
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
SCRIPT = ROOT / "scripts/ci-changes.py"


@dataclass(frozen=True)
class Repository:
    root: Path

    def git(self, *args: str) -> str:
        return subprocess.run(
            ["git", "-C", str(self.root), *args],
            check=True,
            capture_output=True,
            text=True,
        ).stdout.strip()

    def write(self, name: str, text: str = "# Document\n") -> Path:
        path = self.root / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text, encoding="utf-8")
        return path

    def commit(self) -> str:
        self.git("add", "-A")
        self.git(
            "-c", "commit.gpgsign=false", "commit", "-qm", "fixture", "--allow-empty"
        )
        return self.git("rev-parse", "HEAD")

    def merge(self) -> dict[str, str]:
        head = self.git("rev-parse", "HEAD")
        self.git("checkout", "-q", "base")
        base = self.git("rev-parse", "HEAD")
        self.git("-c", "commit.gpgsign=false", "merge", "--no-ff", "-qm", "merge", head)
        return {"PR_BASE_SHA": base, "PR_HEAD_SHA": head}


@contextmanager
def repository() -> Generator[Repository]:
    with tempfile.TemporaryDirectory() as directory:
        repo = Repository(Path(directory))
        repo.git("init", "-q", "-b", "base")
        repo.git("config", "user.name", "CI fixture")
        repo.git("config", "user.email", "ci@example.invalid")
        repo.write("docs/spec/existing.md")
        repo.write("internal/example.go", "package example\n")
        repo.commit()
        repo.git("checkout", "-qb", "pr")
        yield repo


def select(
    repo: Repository,
    context: Mapping[str, str],
    *,
    event: str = "pull_request",
    extra_env: Mapping[str, str] | None = None,
) -> tuple[subprocess.CompletedProcess[str], str]:
    # Keep action outputs out of the fixture's commits.
    with tempfile.TemporaryDirectory() as directory:
        output = Path(directory) / "output"
        env = {
            **os.environ,
            **context,
            "GITHUB_EVENT_NAME": event,
            "GITHUB_OUTPUT": str(output),
            **(extra_env or {}),
        }
        result = subprocess.run(
            [sys.executable, "-B", str(SCRIPT)],
            cwd=repo.root,
            env=env,
            capture_output=True,
            text=True,
            check=False,
        )
        return result, output.read_text() if output.exists() else ""


class ChangeSelectionTests(unittest.TestCase):
    def assert_selection(self, repo: Repository, *, full: bool) -> None:
        repo.commit()
        result, output = select(repo, repo.merge())
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(output, f"full={str(full).lower()}\n")

    def test_prose_additions_edits_and_deletions(self) -> None:
        with repository() as repo:
            repo.write("docs/spec/existing.md", "# Revised\n")
            repo.write("docs/spec/README.md")
            repo.write("docs/research/new-findings.md")
            self.assert_selection(repo, full=False)
        with repository() as repo:
            (repo.root / "docs/spec/existing.md").unlink()
            self.assert_selection(repo, full=False)

    def test_non_prose_paths_and_nonportable_names_keep_full_ci(self) -> None:
        paths = (
            "internal/example.go",
            "go.mod",
            ".github/workflows/ci.yml",
            "docs/agent/topics/runtime.md",
            "docs/runtime-api-v1.md",
            "docs/content-types.md",
            "docs/README.md",
            "README.md",
            "plugins/flats/skills/flats-deploy/SKILL.md",
            ".agents/skills/x/SKILL.md",
            "docs/spec/nested/notes.md",
            "docs/specs/notes.md",
            "docs/spec/notes.go",
            "docs/spec/notes.MD",
            "docs/spec/Notes.md",
            "docs/spec/readme.md",
            "docs/spec/con.md",
            "docs/spec/CON.md",
            "docs/spec/lpt1.md",
            "docs/spec/com9.md",
            "docs/spec/a:b.md",
            "docs/spec/two words.md",
            "docs/spec/line\nfull=false.md",
            "docs/spec/.hidden.md",
            "docs/spec/-flag.md",
        )
        for path in paths:
            with self.subTest(path=path), repository() as repo:
                repo.write(path, "changed\n")
                self.assert_selection(repo, full=True)

    def test_mixed_and_empty_changes_keep_full_ci(self) -> None:
        with repository() as repo:
            repo.write("docs/spec/new.md")
            repo.write("internal/example.go", "package changed\n")
            self.assert_selection(repo, full=True)
        with repository() as repo:
            self.assert_selection(repo, full=True)

    def test_renames_include_both_paths(self) -> None:
        cases = (
            ("internal/example.go", "docs/spec/moved.md", True),
            ("docs/spec/existing.md", "internal/moved.go", True),
            ("docs/spec/existing.md", "docs/research/moved.md", False),
        )
        for old, new, full in cases:
            with self.subTest(old=old, new=new), repository() as repo:
                destination = repo.root / new
                destination.parent.mkdir(parents=True, exist_ok=True)
                (repo.root / old).rename(destination)
                self.assert_selection(repo, full=full)

    def test_symlinks_and_executable_modes_keep_full_ci(self) -> None:
        for mode in ("symlink", "executable"):
            for change in ("add", "delete", "type"):
                with self.subTest(mode=mode, change=change), repository() as repo:
                    if change != "add":
                        repo.git("checkout", "-q", "base")
                    path = repo.write("docs/spec/special.md")
                    if mode == "symlink":
                        path.unlink()
                        path.symlink_to("existing.md")
                    else:
                        path.chmod(0o755)
                    if change != "add":
                        repo.commit()
                        repo.git("checkout", "-q", "pr")
                        repo.git("merge", "--ff-only", "base")
                        path.unlink()
                        if change == "type":
                            repo.write("docs/spec/special.md")
                    self.assert_selection(repo, full=True)

    def test_gitlink_is_not_a_regular_document(self) -> None:
        with repository() as repo:
            sha = repo.git("rev-parse", "HEAD")
            repo.git(
                "update-index",
                "--add",
                "--cacheinfo",
                f"160000,{sha},docs/spec/module.md",
            )
            repo.git("-c", "commit.gpgsign=false", "commit", "-qm", "gitlink")
            result, output = select(repo, repo.merge())
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(output, "full=true\n")

    def test_diff_is_not_limited_to_a_hosted_file_list(self) -> None:
        with repository() as repo:
            for index in range(3101):
                repo.write(f"docs/spec/file-{index}.md")
            # Sorts after the documents, beyond hosted file-list limits.
            repo.write("internal/example.go", "package changed\n")
            self.assert_selection(repo, full=True)

    def test_base_branch_code_changes_are_not_pr_changes(self) -> None:
        with repository() as repo:
            repo.write("docs/spec/proposal.md")
            repo.commit()
            repo.git("checkout", "-q", "base")
            repo.write("internal/base-only.go", "package example\n")
            repo.commit()
            repo.git("checkout", "-q", "pr")
            result, output = select(repo, repo.merge())
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(output, "full=false\n")

    def test_shallow_merge_checkout(self) -> None:
        for depth in (1, 2):
            with self.subTest(depth=depth), repository() as repo:
                repo.write("docs/spec/new.md")
                repo.commit()
                context = repo.merge()
                with tempfile.TemporaryDirectory() as directory:
                    clone = Repository(Path(directory) / "clone")
                    repo.git(
                        "clone",
                        "-q",
                        "--depth",
                        str(depth),
                        repo.root.as_uri(),
                        str(clone.root),
                    )
                    result, output = select(clone, context)
                    if depth == 1:
                        self.assertNotEqual(result.returncode, 0)
                        self.assertEqual(output, "")
                    else:
                        self.assertEqual(result.returncode, 0, result.stderr)
                        self.assertEqual(output, "full=false\n")

    def test_wrong_merge_context_never_emits_a_selection(self) -> None:
        with repository() as repo:
            sha = repo.git("rev-parse", "HEAD")
            result, output = select(repo, {"PR_BASE_SHA": sha, "PR_HEAD_SHA": sha})
            self.assertNotEqual(result.returncode, 0)
            self.assertEqual(output, "")
            repo.write("docs/spec/new.md")
            repo.commit()
            context = repo.merge()
            for key in ("PR_BASE_SHA", "PR_HEAD_SHA"):
                result, output = select(repo, {**context, key: "0" * 40})
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(output, "")

    def test_git_errors_and_malformed_output_never_emit_a_selection(self) -> None:
        for raw, code in ((b"incomplete", 0), (b"bad\0path\0", 0), (b"", 7)):
            with self.subTest(raw=raw, code=code), repository() as repo:
                stub = repo.root / "bin/git"
                stub.parent.mkdir()
                stub.write_text(
                    f"#!{sys.executable}\nimport os, sys\n"
                    "if sys.argv[1] == 'show':\n"
                    "    print(os.environ['PR_BASE_SHA'], os.environ['PR_HEAD_SHA'])\n"
                    "else:\n"
                    f"    sys.stdout.buffer.write({raw!r})\n"
                    f"    sys.exit({code})\n",
                    encoding="utf-8",
                )
                stub.chmod(0o755)
                result, output = select(
                    repo,
                    {"PR_BASE_SHA": "1" * 40, "PR_HEAD_SHA": "2" * 40},
                    extra_env={"PATH": str(stub.parent)},
                )
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(output, "")

    def test_other_events_never_select_documentation_only(self) -> None:
        with repository() as repo:
            for event in ("push", "schedule", "workflow_dispatch", "future_event"):
                with self.subTest(event=event):
                    result, output = select(repo, {}, event=event)
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertEqual(output, "full=true\n")


class JobSelectionTests(unittest.TestCase):
    def test_every_full_suite_job_follows_the_documentation_selection(self) -> None:
        workflow = (ROOT / ".github/workflows/ci.yml").read_text()
        jobs = workflow.split("\njobs:\n", 1)[1]
        names = re.findall(r"^  ([a-z][a-z0-9-]*):$", jobs, re.M)
        # The selector itself, the documentation-only check, the legacy build
        # of pull requests (whose condition the test below covers) and the
        # image publication of main, which follows the test jobs.
        # ScoreboardEvidenceTests covers the job that reads their results.
        own_condition = {"changes", "docs", "legacy-build", "commit-images", "scoreboard-evidence"}
        self.assertTrue(own_condition <= set(names))
        full = ("if: ${{ !cancelled() && (github.event_name != 'pull_request' || "
                "needs.changes.result != 'success' || needs.changes.outputs.full != 'false') }}")
        # The race lanes and the large memory tests run on main and manual dispatch only.
        main_only = {"race", "notebook-memory"}
        main_only_condition = "if: ${{ !cancelled() && github.event_name != 'pull_request' }}"
        for name, body in zip(names, re.split(r"^  [a-z][a-z0-9-]*:$", jobs, flags=re.M)[1:]):
            if name in own_condition:
                continue
            with self.subTest(job=name):
                header = body.split("\n    steps:\n", 1)[0]
                self.assertIn("\n    needs: changes\n", header)
                self.assertIn("\n    " + (main_only_condition if name in main_only else full) + "\n", header)


class WindowsPackageTests(unittest.TestCase):
    def _windows_run_commands(self, job: str) -> dict[str, str]:
        matches = [
            (package, pattern)
            for packages, pattern in re.findall(
                r"go test -v -count=1 ((?:\./internal/\w+ )+)-run '([^']+)'", job
            )
            for package in re.findall(r"\./internal/(\w+)", packages)
        ]
        commands = dict(matches)
        self.assertEqual(len(matches), len(commands))
        return commands

    def _test_functions(self, pattern: str) -> set[str]:
        return {
            name
            for path in (ROOT / "internal").glob(pattern)
            for name in re.findall(r"^func (Test\w+)\(", path.read_text(encoding="utf-8"), re.M)
        }

    def test_windows_keeps_native_regressions(self) -> None:
        workflow = (ROOT / ".github/workflows/ci.yml").read_text(encoding="utf-8")
        job = workflow.split("\n  windows:\n", 1)[1].split("\n  install-macos:\n", 1)[0]
        self.assertIn("run: go test -v -count=1 ./internal/site -json |", job)
        self.assertIn("run: go test -v -count=1 ./internal/config -json |", job)
        commands = self._windows_run_commands(job)
        functions = self._test_functions("core/*_windows_test.go")
        self.assertTrue(functions)
        for name in functions:
            with self.subTest(test=name):
                self.assertIsNotNone(re.fullmatch(commands["core"], name))
        self.assertNotIn("scripts/ci-test.sh", job)
        self.assertNotIn("go list ./...", job)

    def test_windows_runs_the_host_backup_tests(self) -> None:
        workflow = (ROOT / ".github/workflows/ci.yml").read_text(encoding="utf-8")
        job = workflow.split("\n  windows:\n", 1)[1].split("\n  install-macos:\n", 1)[0]
        # docs/spec/host-backup.md requires the whole package on Windows.
        self.assertIn("run: go test -v -count=1 ./internal/backup -json |", job)
        commands = self._windows_run_commands(job)
        # The tests of flats backup with a configured key are in another file.
        configured_key = {
            "TestBackupCommandWithAConfiguredKey",
            "TestBackupCommandRefusesASecondKeyAndSkipsAnUnreadableOne",
        }
        self.assertEqual(configured_key - self._test_functions("app/secretkeypath_cmd_test.go"), set())
        required = {
            "app": self._test_functions("app/backupcmd_test.go") | configured_key,
            "cli": self._test_functions("cli/backup_test.go"),
            "store": self._test_functions("store/txlock_test.go"),
        }
        self.assertIn("TestBackupOfARunningHostRestoresToAWorkingHost", required["app"])
        for package, names in required.items():
            self.assertTrue(names, package)
            for name in names:
                with self.subTest(package=package, test=name):
                    # go test -run searches each name unanchored, as re.search does.
                    self.assertIsNotNone(re.search(commands[package], name))
        # The app package is large, so the job selects its tests by this prefix.
        self.assertEqual(commands["app"], "^TestBackup")

    def test_windows_runs_the_websocket_close_regressions(self) -> None:
        workflow = (ROOT / ".github/workflows/ci.yml").read_text(encoding="utf-8")
        job = workflow.split("\n  windows:\n", 1)[1].split("\n  install-macos:\n", 1)[0]
        self.assertIn("run: go test -v -count=1 ./internal/wsconn -json |", job)
        wsconn_tests = {
            name
            for path in (ROOT / "internal/wsconn").glob("*_test.go")
            for name in re.findall(r"^func (Test\w+)\(", path.read_text(encoding="utf-8"), re.M)
        }
        self.assertTrue(wsconn_tests)
        commands = self._windows_run_commands(job)
        runtime_tests = {
            name
            for path in (ROOT / "internal/runtime").glob("*_test.go")
            for name in re.findall(r"^func (Test\w+)\(", path.read_text(encoding="utf-8"), re.M)
        }
        required = {
            "TestWsCloseDropsLaterMessagesAndKeepsItsCode",
            "TestCloseFrameSurvivesTheWorkerProxy",
            "TestJSMessagesAroundClose",
            "TestHubShutdownEndsAtTheStopDeadline",
            "TestWorkerStopWithSilentSocketsIsNotKilled",
            "TestWorkerClosesItsSocketsAfterTheHTTPDrain",
            "TestManagedDocsStopWithOpenWebSocket",
        }
        self.assertEqual(required - runtime_tests, set())
        # go test -run searches each name unanchored, as re.search does.
        selected = {n for n in runtime_tests if re.search(commands["runtime"], n)}
        self.assertEqual(selected, required)

    def test_windows_builds_its_archive_in_the_same_attempt(self) -> None:
        workflow = (ROOT / ".github/workflows/ci.yml").read_text()
        container = workflow.split("\n  container:\n", 1)[1].split("\n  commit-images:\n", 1)[0]
        windows = workflow.split("\n  windows:\n", 1)[1].split("\n  install-macos:\n", 1)[0]
        self.assertNotIn("windows/amd64", container)
        self.assertIn('FLATS_RELEASE_TARGETS="windows/amd64"', windows)
        self.assertIn('scripts/build-release.sh v0.0.0-ci "$RUNNER_TEMP/dist"', windows)
        self.assertNotIn("download-artifact", windows)
        self.assertNotIn("github.run_attempt", windows)

    def test_windows_results_do_not_depend_on_linux_or_each_other(self) -> None:
        workflow = (ROOT / ".github/workflows/ci.yml").read_text()
        windows = workflow.split("\n  windows:\n", 1)[1].split("\n  install-macos:\n", 1)[0]
        self.assertIn("needs: changes", windows)
        self.assertNotIn("needs.container", windows)
        self.assertNotIn("needs.netbird", windows)
        self.assertEqual(windows.count("!cancelled() && steps.setup.outcome == 'success'"), 8)
        self.assertIn("!cancelled() && steps.archive.outcome == 'success'", windows)

    def test_only_successful_explicit_prose_selection_skips_full_pr_ci(self) -> None:
        workflow = (ROOT / ".github/workflows/ci.yml").read_text()
        for job_name in ("legacy-build", "docs-web", "test", "netbird", "windows", "install-macos", "container"):
            match = re.search(rf"(?ms)^  {job_name}:\n.*?(?=^  [\w-]+:\n|\Z)", workflow)
            assert match is not None
            condition = re.search(r"^    if: (.+)$", match.group(), re.M)
            assert condition is not None
            self.assertIn("!cancelled()", condition.group())
            self.assertIn("needs.changes.result != 'success'", condition.group())
            self.assertIn("needs.changes.outputs.full != 'false'", condition.group())
        docs = workflow.split("\n  docs:\n", 1)[1].split("\n  docs-web:\n", 1)[0]
        self.assertIn("needs.changes.result == 'success'", docs)
        self.assertIn("needs.changes.outputs.full == 'false'", docs)

    def test_main_and_manual_runs_never_replace_each_others_publication(self) -> None:
        workflow = (ROOT / ".github/workflows/ci.yml").read_text()
        group = re.search(r"^  group: (.+)$", workflow, re.M)
        assert group is not None
        self.assertIn("github.event_name == 'pull_request'", group.group())
        self.assertIn("format('pr-{0}', github.event.pull_request.number)", group.group())
        self.assertIn("format('{0}-{1}', github.event_name, github.run_id)", group.group())


class ScoreboardEvidenceTests(unittest.TestCase):
    """The job that compares the feature scoreboard with what CI ran."""

    # The jobs whose results count: docs-web records nothing, its success is enough.
    RECORDING = {"test", "netbird", "sheet-browser", "windows", "install-macos", "container", "notebook-memory"}

    def setUp(self) -> None:
        workflow = (ROOT / ".github/workflows/ci.yml").read_text(encoding="utf-8")
        parts = re.split(r"^  ([a-z][a-z0-9-]*):$", workflow.split("\njobs:\n", 1)[1], flags=re.M)
        self.jobs = dict(zip(parts[1::2], parts[2::2]))

    def test_it_waits_for_every_job_that_records_and_runs_with_them(self) -> None:
        job = self.jobs["scoreboard-evidence"]
        needs = re.search(r"^    needs: \[(.+)\]$", job, re.M)
        assert needs is not None
        self.assertEqual(set(needs.group(1).split(", ")), {"changes", "docs-web", *self.RECORDING})
        condition = re.search(r"^    if: .+$", job, re.M)
        assert condition is not None
        self.assertIn(condition.group(), self.jobs["test"])
        self.assertIn("JOBS: ${{ toJSON(needs) }}", job)
        self.assertIn("LANES: ${{ github.event_name == 'pull_request' && 'pr' || 'main' }}", job)
        self.assertIn("pattern: scoreboard.*\n", job)

    def test_every_recording_job_keeps_its_results(self) -> None:
        keeping = {name for name, job in self.jobs.items() if "- name: Keep the results\n" in job}
        self.assertEqual(keeping, self.RECORDING)
        for name in self.RECORDING:
            with self.subTest(job=name):
                step = self.jobs[name].split("- name: Keep the results\n", 1)[1].split("\n\n", 1)[0]
                lane = ".${{ matrix.lane }}" if name == "test" else ""
                self.assertIn(f"\n          name: scoreboard.{name}{lane}\n", step)
                # A failed job still says what ran, and a repeated one
                # replaces its earlier results.
                self.assertTrue(step.startswith("        if: ${{ !cancelled() }}\n"))
                self.assertIn("\n          overwrite: true\n", step)

    def test_no_test_or_smoke_run_of_these_jobs_goes_unrecorded(self) -> None:
        run = re.compile(r"^\s*(?:run: )?(?:\w+=\S+ )?(?:go test |scripts/ci-(?:test|memory)\.sh )")
        smoke = re.compile(r"^\s*(?:run: )?(?:pwsh -NoProfile -File |python3 -u )?scripts/\S*-smoke\.\w+ ")
        found = {"go": 0, "smoke": 0}
        for name in self.RECORDING:
            job = self.jobs[name]
            pipefail = "\n        shell: bash\n" in job  # GitHub adds pipefail to a named bash
            for step in re.split(r"^      - ", job, flags=re.M)[1:]:
                text = step.replace(" |\n", " |")
                for line in text.splitlines():
                    for kind, pattern, target in (("go", run, "record "), ("smoke", smoke, "| tee ")):
                        if not pattern.match(line):
                            continue
                        found[kind] += 1
                        with self.subTest(job=name, line=line.strip()):
                            self.assertIn(target, line)
                            self.assertTrue(pipefail or "set -o pipefail\n" in step)
        # test, netbird, sheet-browser, notebook-memory and the eight of
        # windows; install-smoke three times, compose-smoke and container-smoke.
        self.assertEqual(found, {"go": 12, "smoke": 5})


if __name__ == "__main__":
    unittest.main()

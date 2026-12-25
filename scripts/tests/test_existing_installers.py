"""Run the actual installer functions without running the privileged installer."""

import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[2]
BASH = os.environ.get("LIGHTNINGOS_TEST_BASH") or shutil.which("bash")
BASELINE = os.environ.get("LIGHTNINGOS_TEST_BASELINE")


def installer_functions(filename, *names):
    if BASELINE:
        contents = subprocess.check_output(
            ["git", "show", f"{BASELINE}:lightningos-light/{filename}"],
            cwd=ROOT,
            encoding="utf-8",
        )
    else:
        contents = (ROOT / "lightningos-light" / filename).read_text(encoding="utf-8")
    definitions = []
    for name in names:
        match = re.search(rf"^{name}\(\) \{{\n.*?^\}}$", contents, re.M | re.S)
        if match is None:
            raise AssertionError(f"{filename}: missing function {name}")
        definitions.append(match[0])
    return "\n".join(definitions) + "\n"


def run_bash(script, stdin="", **env):
    result = subprocess.run(
        [BASH, "-c", "set -Eeuo pipefail\n" + script],
        input=stdin.encode(), capture_output=True, timeout=20,
        env={**os.environ, **env},
    )
    return subprocess.CompletedProcess(
        result.args, result.returncode, result.stdout.decode(), result.stderr.decode(),
    )


@unittest.skipUnless(BASH, "Bash not installed")
class TestInstallerPrompts(unittest.TestCase):
    def test_prompts_preserve_defaults_and_explicit_answers(self):
        for installer in ("install_existing.sh", "install_existing_pi.sh"):
            code = installer_functions(installer, "prompt_yes_no", "prompt_value")
            for stdin, answer, expected_default, yes, no in (
                ("", "", "fallback", "yes", "no"),
                ("\n\n\n\n", "", "fallback", "yes", "no"),
                ("-n\ncustom value\nn\ny\n", "-n", "custom value", "no", "yes"),
            ):
                with self.subTest(installer=installer, stdin=repr(stdin)):
                    run = run_bash(code + r"""
trap 'printf "Unexpected ERR at %s\n" "$BASH_COMMAND" >&2; exit 42' ERR
dsn=$(prompt_value "Optional admin DSN")
if [[ -z "$dsn" ]]; then printf 'provisioning skipped\n'; fi
printf 'value=[%s]\n' "$dsn"
value=$(prompt_value "Question with default" fallback)
printf 'default=[%s]\n' "$value"
if prompt_yes_no "Default yes" y; then echo yes; else echo no; fi
if prompt_yes_no "Default no" n; then echo yes; else echo no; fi
echo continued
""", stdin)
                    self.assertEqual(run.returncode, 0, run.stderr)
                    expected = "" if answer else "provisioning skipped\n"
                    expected += f"value=[{answer}]\ndefault=[{expected_default}]\n{yes}\n{no}\ncontinued\n"
                    self.assertEqual(run.stdout, expected)


@unittest.skipUnless(BASH and sys.platform == "linux", "Linux shell fixtures only")
class TestPostgresSsdMigration(unittest.TestCase):
    def test_existing_service_is_never_moved(self):
        code = installer_functions("install_existing_pi.sh", "ensure_postgres_service")
        run = run_bash(code + r"""
service_exists() { return 0; }
systemctl() { [[ "$*" == 'is-active --quiet postgresql' ]]; }
maybe_move_postgres_data_to_ssd() { echo "unexpected migration"; exit 1; }
ensure_postgres_service allow-install
ensure_postgres_service reuse-only
""")
        self.assertEqual(run.returncode, 0, run.stdout + run.stderr)

    def test_copy_mount_start_failures_and_retry(self):
        code = installer_functions(
            "install_existing_pi.sh",
            "postgres_mount_in_fstab", "postgres_cluster_state", "postgres_cluster_ready",
            "save_postgres_mount", "copy_postgres_to_ssd", "move_fresh_postgres_cluster",
        )
        for case, expected in {
            "success": "stop mount start",
            "not_stopped": "stop start",
            "copy_failed": "stop start",
            "bind_failed": "stop mount start",
            "ssd_unready": "stop mount start stop umount start",
            "fstab_conflict": "stop mount start stop umount start",
            "rollback_stop_failed": "stop mount start stop",
            "nonstandard": "",
        }.items():
            with self.subTest(case=case), tempfile.TemporaryDirectory() as tmp:
                run = run_bash(code + r"""
pg="$FIXTURE/pg"; ssd="$FIXTURE/ssd"; fstab="$FIXTURE/fstab"
unit=postgresql@18-main.service
mkdir -p "$pg/18/main/pg_wal" "$pg/18/main/pg_tblspc"
printf 'block\n' > "$pg/18/main/pg_wal/segment"
: > "$pg/18/main/postmaster.pid"
printf '# original fstab\n' > "$fstab"
online=yes; bound=no; events=""
print_step() { :; }; print_ok() { :; }; print_warn() { :; }; sleep() { :; }
pg_lsclusters() {
  local state=down name=main
  [[ "$online" != yes ]] || state=online
  [[ "$CASE" != nonstandard ]] || name=custom
  printf '18 %s 5432 %s postgres %s/18/main fixture.log\n' "$name" "$state" "$pg"
}
pg_isready() {
  [[ "$online" == yes ]] &&
    [[ "$bound" != yes || "$CASE" != ssd_unready && "$CASE" != rollback_stop_failed ]]
}
systemctl() {
  if [[ "$1" == status ]]; then return 0; fi
  [[ "$2" == "$unit" ]] || exit 3
  events+=" $1"
  case "$1" in
    stop)
      if [[ "$CASE" == not_stopped ]]; then return 0; fi
      if [[ "$CASE" == rollback_stop_failed && "$bound" == yes ]]; then return 1; fi
      online=no
      # Keep the original marker as a directory-free fixture; simulate its
      # removal without touching anything outside the test's temp path.
      if [[ -f "$pg/18/main/postmaster.pid" ]]; then
        mv -- "$pg/18/main/postmaster.pid" "$FIXTURE/pid.off"
      fi
      ;;
    start)
      online=yes
      if [[ "$CASE" == fstab_conflict && "$bound" == yes ]]; then
        printf 'other %s none bind 0 0\n' "$pg" >> "$fstab"
      fi
      ;;
    *) exit 4 ;;
  esac
}
mount() {
  events+=" mount"
  [[ "$*" == "--bind $ssd $pg" && "$online" == no ]] || exit 5
  [[ "$(cat "$ssd/18/main/pg_wal/segment")" == block && ! -e "$ssd/18/main/postmaster.pid" ]] || exit 6
  if [[ "$CASE" == bind_failed ]]; then return 1; fi
  bound=yes
}
mountpoint() { [[ "$bound" == yes ]]; }
umount() {
  events+=" umount"
  [[ "$*" == "-- $pg" && "$bound" == yes && "$online" == no ]] || exit 7
  bound=no
}

if [[ "$CASE" == copy_failed ]]; then mkdir "$ssd"; fi
if move_fresh_postgres_cluster "$pg" "$ssd" "$fstab"; then
  [[ "$CASE" != rollback_stop_failed ]] || exit 8
else
  [[ "$CASE" == rollback_stop_failed ]] || exit 9
fi
[[ "${events# }" == "$EXPECTED" ]] || { printf 'events: %s\n' "$events"; exit 10; }
[[ "$(cat "$pg/18/main/pg_wal/segment")" == block ]]
if [[ "$CASE" == success ]]; then
  grep -Fq "$ssd $pg none bind,nofail," "$fstab"
  [[ "$bound" == yes && "$online" == yes ]]
elif [[ "$CASE" == fstab_conflict ]]; then
  grep -Fq "other $pg none bind 0 0" "$fstab"
  [[ "$bound" == no && "$online" == yes ]]
else
  [[ "$(cat "$fstab")" == '# original fstab' ]]
  case "$CASE" in
    not_stopped|nonstandard) [[ ! -e "$ssd" ]] ;;
    ssd_unready|copy_failed|bind_failed) [[ "$bound" == no && "$online" == yes ]] ;;
    rollback_stop_failed) [[ "$bound" == yes ]] ;;
  esac
fi
""", FIXTURE=tmp, CASE=case, EXPECTED=expected)
                self.assertEqual(run.returncode, 0, run.stdout + run.stderr)


@unittest.skipUnless(BASH, "Bash not installed")
class TestPrivilegedBrokerPrereqs(unittest.TestCase):
    STUBS = r"""
print_step() { :; }
print_ok() { :; }
print_warn() { echo "WARN $1"; }
apt-get() { echo "apt-get $*" >&2; }
install() { echo "install $*"; }
"""

    def test_die_reports_and_stops(self):
        for installer in ("install.sh", "install_existing.sh", "install_existing_pi.sh"):
            with self.subTest(installer=installer):
                run = run_bash(installer_functions(installer, "die") + 'die "broken step"\necho unreachable\n')
                self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
                self.assertIn("[ERROR] broken step", run.stderr)
                self.assertNotIn("unreachable", run.stdout)

    def test_missing_jq_and_ufw_directory_are_provided(self):
        for installer in ("install_existing.sh", "install_existing_pi.sh"):
            code = installer_functions(installer, "die", "ensure_privileged_broker_prereqs")
            with self.subTest(installer=installer, jq="missing"):
                run = run_bash(self.STUBS + code + r"""
command() { if [[ "${2:-}" == jq ]]; then return 1; fi; builtin command "$@"; }
ensure_privileged_broker_prereqs
""")
                self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
                self.assertIn("apt-get install -y jq", run.stderr)
                created = "install -d -o root -g root -m 0755 /etc/ufw" in run.stdout
                self.assertEqual(created, "created an empty /etc/ufw" in run.stdout)
            with self.subTest(installer=installer, jq="present"):
                run = run_bash(self.STUBS + code + r"""
jq() { :; }
ensure_privileged_broker_prereqs
""")
                self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
                self.assertNotIn("apt-get", run.stderr)
            with self.subTest(installer=installer, jq="missing, no apt"):
                run = run_bash(self.STUBS + code + r"""
command() { case "${2:-}" in jq|apt-get) return 1 ;; esac; builtin command "$@"; }
ensure_privileged_broker_prereqs
""")
                self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
                self.assertIn("jq is required", run.stderr)

    def test_new_install_also_provides_the_ufw_directory(self):
        text = (ROOT / "lightningos-light" / "install.sh").read_text(encoding="utf8")
        self.assertIn('if [[ ! -e /etc/ufw ]]; then\n    install -d -o root -g root -m 0755 /etc/ufw', text)


class TestManagerServiceAbsent(unittest.TestCase):
    """A rerun after a failed first install must not stop at the pre-install snapshot."""

    @unittest.skipIf(os.path.lexists("/etc/systemd/system/lightningos-manager.service"), "host has a manager unit")
    def test_absent_only_when_systemd_knows_no_unit(self):
        for installer in ("install_existing.sh", "install_existing_pi.sh"):
            code = installer_functions(installer, "manager_service_absent")
            for state, expected in (("not-found", "absent"), ("loaded", "present"), ("masked", "present"), ("", "present")):
                with self.subTest(installer=installer, state=state):
                    run = run_bash('systemctl() { echo "%s"; }\n' % state + code +
                                   'if manager_service_absent; then echo absent; else echo present; fi\n')
                    self.assertEqual(run.stdout.strip(), expected, run.stdout + run.stderr)

    def test_snapshot_is_deferred_or_fails_with_a_message(self):
        for installer in ("install_existing.sh", "install_existing_pi.sh"):
            with self.subTest(installer=installer):
                text = (ROOT / "lightningos-light" / installer).read_text(encoding="utf8")
                self.assertIn("if manager_service_absent; then\n      prepare_after_install=1", text)
                self.assertRegex(text, r"--prepare-cutover-only \|\|\n\s+die \"Could not snapshot")


if __name__ == "__main__":
    unittest.main()

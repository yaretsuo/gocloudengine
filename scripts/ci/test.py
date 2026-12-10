#!/usr/bin/env python3
"""Run bounded tests, retain JSON evidence and reject silently absent SQL tests."""
import argparse
import json
import os
from pathlib import Path
import subprocess
import time

from tools import ROOT
from docker_guard import inspect_docker

CRITICAL = [
    "TestMoveAndDeleteFolderAreSerialized", "TestB3ParallelPayloadsCannotShareQuota",
    "TestB3ConcurrentReservationsAndAtomicConversion", "TestUploadCompletionWireCommitEOF",
    "TestB3ReservationSurvivesWireCommitEOF", "TestB4ConcurrentRotationAndReuse",
    "TestB4TOTPConcurrentLoginAndRollback", "TestB4ConcurrentEnrollmentAndSessionRevocation",
    "TestB4RevokeFamilyWaitsForConcurrentRotation", "TestB7JanitorDuringUploadFinalization",
    "TestB6JanitorDeepChainAndBoundedPass", "TestB6DatabaseOutageForbidsDestructiveMaintenance",
    "TestBeta5RestoreJanitorBarriers",
    "TestUploadSessionFinalizeWireCommitEOF", "TestUploadSessionConcurrentQuotaAndTerminalRace",
    "TestRC32ConcurrentPasswordCompletion", "TestRC33ConcurrentPromotion", "TestRC34ApplyConcurrent",
    "TestRC35AdminLastActiveAndConcurrentWrites", "TestRC35AdminRechecksAuthorityAfterWaiting",
    "TestRC35AdminQuotaWaitsForA02Reservation", "TestRC35AdminRevocationWaitsForLoginAndRefresh",
]
REQUIRED = CRITICAL + ["TestPostgresVersion", "TestBeta5SearchSQLAndPagination", "TestBeta5TrashRestoreAndPublicLinks", "TestBeta5LegacyTrashUpgrade", "TestUploadMigrationPreservesLegacyFiles",
                       "TestUploadSessionsResumeAndQuota", "TestUploadSessionDiskAdmissionAndCleanup", "TestMigrationPreservesZeroQuota",
                       "TestBeta7UploadLimitsAndEarlyRejection", "TestBeta7ConcurrentNamesAndLegacySearch", "TestBeta7PermanentTrashAndQuota", "TestBeta7PurgeAndRestoreAreSerialized",
                       "TestB6IndexMigrationPreservesExistingRows", "TestProductionServeRolloutAndWorkerLifecycle",
    "TestB71ArchiveExtractionStaysInsideRoot",
    "TestMigrationRunnerLegacyVersions", "TestMigrationRunnerFreshAndReset",
    "TestMigrationRunnerDirtyAndInvalidStates", "TestMigrationRunnerFailedDownSentinel",
    "TestMigrationRunnerFileRollback", "TestMigrationRunnerConcurrentSerialization",
    "TestMigrationRunnerGracefulCancellation", "TestMigrationRunnerWireCommitUnknown", "TestMigrationCLIStateCompatibility",
    "TestRC3CleanSchema", "TestRC3UpgradePreservesUsersAndSessions", "TestRC3RuntimeGrants", "TestRC3AuditRetention",
    "TestRC32BlockedAccountAndPublicShare", "TestRC33Setup", "TestRC33OperatorCLI", "TestRC33RecoverAdminTOTP",
    "TestRC33RecoveryCLIUsesControllingTTY", "TestRC34ReauthHTTP", "TestRC34ApplyBoundParameters",
    "TestRC35AdminRoutesAuthorizationAndFileIsolation", "TestRC35AdminAuditRollbackAndUnknownCommit",
    "TestRC36JanitorAuditAndConfirmationsBatches", "TestRC36StoragePageTrashAndA02",
    "TestRC46dPasswordChange", "TestRC46dPasswordChangeTOTP", "TestRC46dPasswordChangeAuthorization",
    "TestRC46dPasswordChangeRateLimits", "TestRC46dPasswordChangeAtomicRollback", "TestRC46dPasswordChangeWinsRaces",
    "TestRC46dPasswordChangeAfterRotation", "TestRC46dPasswordChangeLosesToAdminReset",
    "TestRC46dPasswordChangeLosesToFactorActivation", "TestRC46dPasswordAuditMigrationPreservesHistory"]


def run(group, major):
    output = ROOT / "artifacts" / (group + ("-pg"+major if group in ("integration", "critical") else ""))
    output.mkdir(parents=True, exist_ok=True)
    (output/"summary.json").unlink(missing_ok=True)
    command = ["go", "test", "-mod=readonly", "-json", "-count=1", "-timeout=10m"]
    environment = os.environ.copy()
    expected = []
    if group in ("integration", "critical"):
        inspect_docker()
        pins = json.loads((ROOT / "scripts/ci/images.lock.json").read_text())
        environment["GOCLOUD_TEST_POSTGRES_IMAGE"] = pins["postgres"+major]
        # Inherited crash-helper/profiling controls must not suppress the suite.
        for name in ("GOCLOUD_RECOVERY_CHILD", "B6_SQL_BASELINE"):
            environment.pop(name, None)
        command += ["-race", "-tags=integration"]
        expected = REQUIRED if group == "integration" else CRITICAL
        if group == "critical":
            command += ["-count=3", "-run", "^("+"|".join(CRITICAL)+")$"]
        command += ["./test/integration", "./cmd/app"] if group == "integration" else ["./test/integration"]
    else:
        if group == "race":
            command += ["-race"]
        command += ["./..."]
    start = time.monotonic()
    with (output / "test.jsonl").open("w") as log:
        result = subprocess.run(command, cwd=ROOT, env=environment, stdout=log, stderr=subprocess.STDOUT, timeout=900, check=False)
    passed = {}
    failed = []
    for line in (output / "test.jsonl").read_text().splitlines():
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            continue
        name = event.get("Test", "")
        if event.get("Action") == "pass" and name and "/" not in name:
            passed[name] = passed.get(name, 0)+1
        if event.get("Action") == "fail" or (event.get("Action") == "skip" and group in ("integration", "critical")):
            failed.append(event)
    missing = [name for name in expected if passed.get(name, 0) < (3 if group == "critical" else 1)]
    summary = {"command": command, "seconds": round(time.monotonic()-start, 2), "exit_code": result.returncode,
               "top_level_passes": sum(passed.values()), "missing_required_tests": missing, "failures": failed}
    (output / "summary.json").write_text(json.dumps(summary, indent=2)+"\n")
    print(json.dumps(summary), flush=True)
    if result.returncode or failed or missing or not passed:
        print((output / "test.jsonl").read_text()[-18000:])
        raise SystemExit(1)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("group", choices=("unit", "race", "integration", "critical"))
    parser.add_argument("--postgres", choices=("16", "17"), default="17")
    args = parser.parse_args()
    run(args.group, args.postgres)

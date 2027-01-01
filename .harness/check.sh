#!/bin/sh
# Local checks work without a GitHub session or a running Docker daemon.
set -eu
cd "$(dirname "$0")/.."
unset STACKFORK_LIVE STACKFORK_UPDATE_GOLDEN GOFLAGS GITLEAKS_CONFIG GITLEAKS_CONFIG_TOML
usage() {
  echo "usage: .harness/check.sh [--preflight|--macos|--live|--engine-cli|--engine-vm|--engine-checkout|--engine-standalone]" >&2
  exit 2
}
case ${1:-} in
  ''|--macos|--live|--preflight|--engine-cli|--engine-vm|--engine-checkout|--engine-standalone) ;;
  *) usage ;;
esac
[ "$#" -le 1 ] || usage
require() {
  command -v "$1" >/dev/null 2>&1 || { echo "Install $1 to run local checks." >&2; exit 1; }
}
require git
# Include files removed by a later commit. Only inspect the branch being sent.
base=${STACKFORK_CHECK_BASE:-origin/main}
if git rev-parse --verify --quiet "$base^{commit}" >/dev/null; then
  range="$(git merge-base "$base" HEAD)..HEAD"
else
  range=HEAD
fi
tracked=$(git ls-files -- .harness-run)
history=$(git log -1 --full-history --format=%H "$range" -- .harness-run)
if [ -n "$tracked$history" ]; then
  echo "Remove local reports from the index and outgoing commits." >&2
  exit 1
fi
git diff --check
git diff --cached --check
for tool in actionlint gitleaks go node; do require "$tool"; done
actionlint
gitleaks git --config .gitleaks.toml --no-banner --redact --log-opts=HEAD .
gitleaks git --config .gitleaks.toml --no-banner --redact --staged .
node --check internal/dashboard/static/app.js
sh -n install.sh
bash -n scripts/build-macos-app.sh
[ "${1:-}" != --preflight ] || exit 0

# The tagged suites are opt-in. A missing or skipped case must not
# count as a successful integration run.
run_cases() {
  required=$1
  shift
  if ! result=$(go test -v -count=1 "$@" 2>&1); then
    printf '%s\n' "$result" >&2
    return 1
  fi
  printf '%s\n' "$result"
  if printf '%s\n' "$result" | grep -qE '^[[:space:]]*--- SKIP:'; then
    echo "An integration test was skipped." >&2
    return 1
  fi
  for name in $required; do
    printf '%s\n' "$result" | grep -q "^[[:space:]]*--- PASS: $name " || {
      echo "Missing passing test $name" >&2
      return 1
    }
  done
}

case ${1:-} in
  --engine-cli)
    require docker
    require docker-compose
    run_cases 'TestDockerClient TestDockerList TestComposePS TestDockerLaunch TestDockerJob TestDockerJob/success TestDockerJob/nonzero TestDockerJob/silent TestDockerJob/refused TestDockerJob/failure TestDockerJob/killed TestDockerHello TestDockerHello/success TestDockerHello/refused TestDockerComposeJob TestDockerComposeJob/success TestDockerComposeJob/nonzero TestDockerComposeJob/large TestDockerComposeJob/silent TestDockerComposeJob/refused TestDockerComposeJob/failure TestDockerComposeJob/interrupted TestDockerComposeJob/killed TestDockerComposeJob/owners TestDockerComposeTerminal TestDockerComposeTerminal/finished TestDockerComposeTerminal/interrupted TestEngineInventory' \
      -race -tags enginecli -run '^Test(DockerClient|DockerList|ComposePS|DockerLaunch|DockerJob|DockerHello|DockerComposeJob|DockerComposeTerminal|EngineInventory)$' \
      ./internal/engine/dockerapi ./internal/inventory
    # Only Apple silicon has the Apple job server. These are separate commands,
    # so a failed lookup stops the check.
    host_os=$(go env GOHOSTOS)
    host_arch=$(go env GOHOSTARCH)
    if [ "$host_os/$host_arch" = darwin/arm64 ]; then
      run_cases 'TestComposeJobServer TestComposeJobServer/success TestComposeJobServer/nonzero TestComposeJobServer/refused TestComposeJobServer/once TestComposeJobServer/canceled TestComposeJobServer/invalid' \
        -race -tags enginecli -run '^TestComposeJobServer$' ./internal/engine/apple
    fi
    exit 0
    ;;
  --engine-vm|--engine-checkout|--engine-standalone)
    [ "$(go env GOHOSTOS)/$(go env GOHOSTARCH)" = darwin/arm64 ] || {
      echo "The guest tests need an Apple silicon Mac." >&2
      exit 1
    }
    : "${STACKFORK_VM_INPUTS:?Set the kernel and module directory}"
    : "${STACKFORK_VM_MKE2FS:?Set the absolute path to mke2fs}"
    if [ "$1" = --engine-checkout ]; then
      require docker
      require docker-compose
      # Repeated VM boots and port recovery share one Go test package deadline.
      run_cases 'TestDormantView TestPairDiskAdmission TestReadSession TestReadRenewal TestPreparedCheckouts TestPreparedCheckouts/main TestPreparedCheckouts/stable TestPreparedCheckouts/stable/recovery TestPreparedCheckouts/probe TestPreparedCheckouts/cycle TestPreparedCheckouts/cycle/before-arm TestPreparedCheckouts/cycle/resume TestPreparedCheckouts/cycle/stop TestPreparedCheckouts/cycle/changed TestPreparedCheckouts/cycle/handoff TestPreparedCheckouts/cycle/handoff-recover TestPreparedCheckouts/cycle/read-admission TestPreparedCheckouts/cycle/handoff-reads TestPreparedCheckouts/cycle/handoff-reads-session TestPreparedCheckouts/cycle/handoff-reads-session-recover TestPreparedCheckouts/cycle/handoff-reads-renew TestPreparedCheckouts/cycle/handoff-reads-renew-stop TestPreparedCheckouts/cycle/handoff-reads-renew-changed TestPreparedCheckouts/cycle/handoff-reads-recover TestPreparedCheckouts/cycle/handoff-reads-stop TestPreparedCheckouts/cycle/loss TestPreparedCheckouts/cycle/loss-stop TestPreparedCheckouts/cycle/phases TestPreparedCheckouts/cycle/repeat TestPreparedCheckouts/cycle/repeat-warm-stop TestPreparedCheckouts/cycle/repeat-stop TestPreparedCheckouts/cycle/repeat-changed TestPreparedCheckouts/cycle/repeat-idle TestPreparedCheckouts/cycle/repeat-active TestPreparedCheckouts/cycle/repeat-idle-stop TestPreparedCheckouts/cycle/repeat-recover TestPreparedCheckouts/cycle/repeat-cancel TestPreparedCheckouts/cycle/repeat-manual TestPreparedCheckouts/cycle/repeat-failed-stop TestPreparedCheckouts/cycle/receipt TestPreparedCheckouts/cycle/checkpoint TestPreparedCheckouts/cycle/handoff-reads-checkpoint TestPreparedCheckouts/cycle/handoff-reads-cancel TestPreparedCheckouts/cycle/warm-admission TestPreparedCheckouts/topic TestPreparedCheckouts/interrupted-write TestPreparedCheckouts/shared-wake TestPreparedCheckouts/interrupted-wake TestPreparedCheckouts/stopped-retry TestPreparedCheckouts/in-place-retry TestPreparedCheckouts/paired TestPreparedCheckouts/paired-volumes' \
        -race -timeout 15m -tags enginevm,enginecli \
        -run '^(TestDormantView|TestPairDiskAdmission|TestReadSession|TestReadRenewal|TestPreparedCheckouts)$' ./internal/engine/apple
      # The Docker client runs one approved guest job here. It needs no daemon.
      run_cases 'TestDockerGuestJob TestDockerGuestJob/exit TestDockerGuestJob/changed_image TestDockerGuestJob/killed_client
        TestDockerJobEndpoint TestDockerJobEndpoint/delivered TestDockerJobEndpoint/failed TestDockerJobEndpoint/canceled TestDockerJobEndpoint/stopped_client
        TestDockerJobDiagnostics TestDockerJobDiagnostics/requests TestDockerJobDiagnostics/output TestDockerJobDiagnostics/refusal
        TestDockerJobDiagnostics/owner TestDockerJobDiagnostics/client TestDockerJobDiagnostics/cli TestDockerJobDiagnostics/cli_output' \
        -race -timeout 5m -tags enginevm,enginecli -run '^(TestDockerGuestJob|TestDockerJobEndpoint|TestDockerJobDiagnostics)$' ./internal/engine/apple
      # The ordinary command refuses other arguments, and no failed check of it
      # reports what it printed.
      run_cases 'TestEngineArguments TestEngineHelp TestEngineDiagnostics TestEngineDiagnostics/stdout TestEngineDiagnostics/stderr TestEngineDiagnostics/code' \
        -race -timeout 2m -run '^(TestEngineArguments|TestEngineHelp|TestEngineDiagnostics)$' ./internal/cli
      # The same client uses the ordinary Stackfork executable. Its builds and
      # guest boots get a limit of their own.
      run_cases 'TestBuiltDockerJob TestBuiltDockerJob/refused TestBuiltDockerJob/exit TestBuiltDockerJob/wrong_image TestBuiltDockerJob/interrupted_idle
        TestBuiltDockerJob/interrupted TestBuiltDockerJob/killed_client TestBuiltDockerJob/killed_helper TestBuiltDockerJob/killed_cli
        TestBuiltDockerJob/replaced_socket TestBuiltDockerJob/replaced_copy TestBuiltDockerJob/replaced_boot' \
        -race -timeout 10m -tags enginevm,enginecli -run '^TestBuiltDockerJob$' ./internal/engine/apple
      # The official image isn't in this repository. A small test program takes
      # its place here, so this never replaces a run with the real files.
      run_cases 'TestBuiltDockerHello TestBuiltDockerHello/refused TestBuiltDockerHello/exit TestBuiltDockerHello/wrong_request
        TestBuiltDockerHello/failed_exec TestBuiltDockerHello/interrupted TestBuiltDockerHello/killed_client' \
        -race -timeout 10m -tags enginevm,enginecli -run '^TestBuiltDockerHello$' ./internal/engine/apple
    elif [ "$1" = --engine-standalone ]; then
      # These tags also build the live Docker handoff. Name each test in full,
      # so that the pattern can never select a test that needs a daemon.
      run_cases 'TestStandaloneBuildIsolation TestStandaloneStatusCLI TestStandaloneIdleCleanup TestStandaloneIdleCLI TestStandaloneIdleReadURLCLI TestStandaloneCheckpointCLI TestStandaloneRecoveryCLI TestStandaloneRecoveryReadURLCLI TestStandalonePairOutput TestStandalonePairOutput/empty TestStandalonePairOutput/short TestStandalonePairOutput/deadline TestStandalonePairOutput/closed TestStandalonePairOutput/complete TestStandalonePairCLI TestStandalonePairIdleCLI TestStandalonePairReopenCLI TestStandalonePairReopenCLI/plain TestStandalonePairReopenCLI/idle' \
        -race -timeout 15m -tags enginevm,enginecli,enginehandoff \
        -run '^(TestStandaloneBuildIsolation|TestStandaloneStatusCLI|TestStandaloneIdleCleanup|TestStandaloneIdleCLI|TestStandaloneIdleReadURLCLI|TestStandaloneCheckpointCLI|TestStandaloneRecoveryCLI|TestStandaloneRecoveryReadURLCLI|TestStandalonePairOutput|TestStandalonePairCLI|TestStandalonePairIdleCLI|TestStandalonePairReopenCLI)$' ./internal/engine/apple
      # The trials above use most of their 15 minutes. The next four each get
      # their own.
      run_cases 'TestStandalonePairServeCLI TestStandalonePairServeCLI/plain TestStandalonePairServeCLI/idle' \
        -race -timeout 15m -tags enginevm,enginecli,enginehandoff \
        -run '^(TestStandalonePairServeCLI)$' ./internal/engine/apple
      run_cases 'TestStandalonePairWarmCLI TestStandalonePairWarmCLI/plain TestStandalonePairWarmCLI/idle' \
        -race -timeout 15m -tags enginevm,enginecli,enginehandoff \
        -run '^(TestStandalonePairWarmCLI)$' ./internal/engine/apple
      run_cases 'TestStandalonePairSaveCLI TestStandalonePairSaveCLI/finished TestStandalonePairSaveCLI/unfinished' \
        -race -timeout 15m -tags enginevm,enginecli,enginehandoff \
        -run '^(TestStandalonePairSaveCLI)$' ./internal/engine/apple
      run_cases 'TestStandalonePairVerifyCLI TestStandalonePairVerifyCLI/saved TestStandalonePairVerifyCLI/idle' \
        -race -timeout 15m -tags enginevm,enginecli,enginehandoff \
        -run '^(TestStandalonePairVerifyCLI)$' ./internal/engine/apple
    else
      # Go's package wildcards skip testdata. Build the offline Linux control
      # and check the status pipes on the host before booting the API.
      GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o /dev/null ./internal/engine/buildstatus/testdata/stdio
      run_cases 'TestSession TestRejectChallenge TestRejectVolume TestRejectedCreate TestRejectOwner TestRejectOwner/uid TestRejectOwner/gid TestSupervisorSession' \
        -race ./internal/engine/apple/testdata/status
      run_cases 'TestJobExchange TestJobExchange/output TestJobExchange/limit TestJobExchange/silent TestJobRequestRefusals TestJobRequestRefusals/image
        TestJobRequestRefusals/key TestJobRequestRefusals/bytes TestJobReplyRefusals TestJobReplyRefusals/version TestJobReplyRefusals/exit
        TestJobReplyRefusals/reserved TestJobReplyRefusals/split TestJobReplyRefusals/length TestJobReplyRefusals/stdout TestJobReplyRefusals/stderr
        TestJobReplyRefusals/mac TestJobReplyRefusals/truncated TestJobReplyRefusals/empty TestJobReplyRefusals/replayed TestJobInterrupted
        TestJobInterrupted/failed_run TestJobInterrupted/large_output TestJobInterrupted/canceled TestJobInterrupted/extra_input' \
        -race ./internal/engine/apple/testdata/probe
      # This package boots many guests, one after another. Give it more than
      # Go's default 10 minutes. The tests keep their own shorter deadlines.
      run_cases 'TestGuestControl TestColdReadiness TestAPILoss TestGuestVolumeRecovery TestPostgresDisk TestPostgresRowDigest TestRetireProjectSeries TestSharedWake TestStatusImage TestStatusImage/valid TestStatusImage/api_as_status TestStatusImage/status_as_api TestGuestBuildStatus TestGuestBuildStatus/create TestGuestBuildStatus/resume TestGuestBuildStatus/restore
        TestStatusRelay TestStatusRelay/valid TestStatusRelay/stale TestStatusRelay/different TestStatusRelay/truncated TestStatusRelay/padded
        TestStatusRelay/series TestStatusRelay/owner TestStatusRelay/generation TestStatusRelay/cancel_create
        TestStatusBundle TestStatusBundle/init TestStatusBundle/launcher TestStatusBundle/status TestStatusBundle/blank
        TestStatusCreateRefusals TestStatusCreateIdentity TestStatusCreateOnce TestStatusCreateUnfinished
        TestStatusCreateUnfinished/cancel TestStatusCreateUnfinished/suspend TestStatusCreateUnfinished/changed
        TestStatusCreateUnfinished/lost_reply TestStatusCreateUnfinished/other_record TestStatusCreateUnfinished/extra_job
        TestStatusCreateUnfinished/unclean_exit TestStatusCreateUnfinished/unwritten_disk TestStatusCreateUnfinished/replaced_disk
        TestStatusCreateReservation TestStatusCreateReservation/setup TestStatusCreateReservation/boot
        TestStatusCreateReservation/late_wait TestStatusCreateReservation/late_close TestStatusCreateReservation/clean_close
        TestStatusCreateHelper TestStatusCreateHelper/refusals TestStatusCreateHelper/interrupted
        TestStatusCreateHelper/blocked_output TestStatusCreateHelper/closed_output
        TestStatusCreateHelper/passed TestStatusCreateHelper/failed
        TestStatusCreateHelper/passed/read TestStatusCreateHelper/passed/read_refusals
        TestStatusCreateHelper/passed/read_interrupted TestStatusCreateHelper/failed/read
        TestStatusCreateHelper/passed/serve_refusals TestStatusCreateHelper/passed/serve_closed_output TestStatusCreateHelper/passed/serve_blocked_output
        TestStatusCreateHelper/passed/serve_owner TestStatusCreateHelper/passed/serve_owner/no_pipe TestStatusCreateHelper/passed/serve_owner/input
        TestStatusCreateHelper/passed/serve_owner/waiting TestStatusCreateHelper/passed/serve_owner/data TestStatusCreateHelper/passed/serve_owner/standalone
        TestStatusCreateHelper/passed/serve_owned_completion TestStatusCreateHelper/passed/serve_owned_visits TestStatusCreateHelper/passed/serve_owned_wait TestStatusCreateHelper/passed/serve_owner_lost_in_a_visit
        TestStatusCreateHelper/passed/serve_takeover TestStatusCreateHelper/passed/serve_blocked_completion
        TestStatusReadRoute TestStatusRead TestStatusRead/changed_copy TestStatusRead/unchanged_copy
        TestStatusReadRefusals TestStatusReadUnfinished TestStatusReadFailures
        TestStatusReadFailures/cancel TestStatusReadFailures/suspend TestStatusReadFailures/changed_checkout
        TestStatusReadFailures/replaced_source TestStatusReadFailures/lost_reply TestStatusReadFailures/other_record
        TestStatusReadFailures/extra_job TestStatusReadFailures/unclean_exit TestStatusReadFailures/replaced_copy
        TestStatusDemand TestStatusDemandVisits TestStatusDemandRequests TestStatusDemandAdmission TestStatusDemandBusy TestStatusDemandRefusals
        TestStatusDemandPublication TestStatusDemandPublication/short TestStatusDemandPublication/failed TestStatusDemandPublication/late_error TestStatusDemandTakeover
        TestStatusDemandFailures TestStatusDemandFailures/deadline TestStatusDemandFailures/cancel_boot TestStatusDemandFailures/lost_port
        TestStatusDemandFailures/replaced_source TestStatusDemandFailures/changed_between_visits TestStatusDemandFailures/changed_during_boot
        TestStatusDemandFailures/suspend TestStatusDemandFailures/other_record TestStatusDemandFailures/lost_reply
        TestStatusDemandReserved TestStatusDemandReserved/disk TestStatusDemandReserved/journal TestStatusDemandCanceled TestStatusDemandCanceled/canceled
        TestStatusDemandCanceled/expired TestStatusDemandCanceled/failed TestStatusDemandCanceled/written
        TestStatusDemandWait TestStatusDemandWaitLimit TestStatusDemandWaitRefusals TestStatusDemandWaitRefusals/deadline TestStatusDemandWaitRefusals/expired_before_a_bind TestStatusDemandWaitRefusals/expired_after_a_check
        TestStatusDemandWaitRefusals/expired_after_a_bind TestStatusDemandWaitRefusals/end_of_the_session TestStatusDemandWaitRefusals/canceled TestStatusDemandWaitRefusals/changed_checkout
        TestStatusDemandWaitRefusals/changed_after_a_bind TestStatusDemandWaitRefusals/replaced_disk TestStatusDemandWaitRefusals/other_error TestStatusDemandWaitRefusals/listener TestStatusDemandWaitRefusals/late_listener
        TestStatusDemandReplyDeadline TestStatusDemandReplyDeadline/owner TestStatusDemandReplyDeadline/connection
        TestStatusDemandBlockedReply TestStatusDemandBlockedReply/verified TestStatusDemandBlockedReply/failed
        TestStatusDemandFailures/replaced_before_launch TestStatusDemandFailures/replaced_journal TestStatusDemandFailures/replaced_during_boot
        TestStatusDemandFailures/unclean_exit TestStatusDemandFailures/lost_client TestStatusDemandVM
        TestStatusCreateHelper/passed/serve_owned_warm TestStatusCreateHelper/passed/serve_owned_warm_lost
        TestStatusCommandServeWarm
        TestStatusCommandServeWarm/2/false/served TestStatusCommandServeWarm/2/false/failed_end_after_the_visits TestStatusCommandServeWarm/2/false/busy_port
        TestStatusCommandServeWarm/2/false/older_helper TestStatusCommandServeWarm/2/false/older_helper_without_the_option
        TestStatusCommandServeWarm/2/true/served TestStatusCommandServeWarm/2/true/failed_end_after_the_visits TestStatusCommandServeWarm/2/true/busy_port
        TestStatusCommandServeWarm/2/true/older_helper TestStatusCommandServeWarm/2/true/older_helper_without_the_option
        TestStatusCommandServeWarm/3/false/served TestStatusCommandServeWarm/3/false/failed_end_after_the_visits TestStatusCommandServeWarm/3/false/busy_port
        TestStatusCommandServeWarm/3/false/older_helper TestStatusCommandServeWarm/3/false/older_helper_without_the_option
        TestStatusCommandServeWarm/3/true/served TestStatusCommandServeWarm/3/true/failed_end_after_the_visits TestStatusCommandServeWarm/3/true/busy_port
        TestStatusCommandServeWarm/3/true/older_helper TestStatusCommandServeWarm/3/true/older_helper_without_the_option
        TestStatusWarmLimits TestStatusWarmRoute TestStatusWarmSeries TestStatusWarm TestStatusWarmOldGuest
        TestStatusWarmCutoff TestStatusWarmCutoff/in_time TestStatusWarmCutoff/idle TestStatusWarmCutoff/old
        TestStatusWarmLateOwner TestStatusWarmLateOwner/idle TestStatusWarmLateOwner/old
        TestStatusWarmCarried TestStatusWarmHandoff TestStatusWarmClosed TestStatusWarmSleepBetween
        TestStatusWarmWake TestStatusWarmWake/clean_end TestStatusWarmWake/unclean_end
        TestStatusWarmFailures TestStatusWarmFailures/first_read TestStatusWarmFailures/later_read TestStatusWarmFailures/lost_reply
        TestStatusWarmFailures/extra_job TestStatusWarmFailures/spare_read TestStatusWarmFailures/last_spare_read TestStatusWarmFailures/unclean_exit
        TestStatusWarmFailures/replaced_copy TestStatusWarmFailures/changed_checkout TestStatusWarmFailures/changed_checkout_while_idle
        TestStatusWarmFailures/replaced_source TestStatusWarmFailures/replaced_source_while_idle TestStatusWarmFailures/suspend
        TestStatusWarmFailures/suspend_while_idle TestStatusWarmFailures/lost_guest TestStatusWarmFailures/lost_port
        TestStatusWarmFailures/canceled TestStatusWarmFailures/deadline
        TestStatusWarmVM TestStatusWarmVM/owner TestStatusWarmVM/CLI
        TestPairCommand TestPairCommand/verified TestPairCommand/split_lines TestPairCommand/no_result TestPairCommand/failed TestPairCommand/killed
        TestPairCommand/extra_output TestPairCommand/long_output TestPairCommand/diagnostics TestPairCommand/one_url TestPairCommand/result_only
        TestPairCommand/silent TestPairCommand/refused TestPairCommand/older_helper TestPairCommand/claimed_then_refused TestPairCommand/crossed_urls
        TestPairCommandRefusals TestPairCommandRefusals/same_project TestPairCommandRefusals/same_checkout TestPairCommandRefusals/same_state
        TestPairCommandRefusals/crossed_states TestPairCommandRefusals/same_port TestPairCommandRefusals/linked_root TestPairCommandRefusals/linked_state
        TestPairCommandRefusals/unclean_state TestPairCommandRefusals/nested_checkout TestPairCommandRefusals/relative_bundle
        TestPairCommandRefusals/linked_bundle TestPairCommandRefusals/bundle_in_checkout TestPairCommandRefusals/bundle_in_state
        TestPairCommandRefusals/checkout_in_bundle TestPairCommandRefusals/relative_inputs TestPairCommandRefusals/inputs_in_checkout
        TestPairCommandRefusals/inputs_in_state TestPairCommandRefusals/inputs_as_bundle TestPairCommandRefusals/earlier_pair
        TestPairCommandRefusals/earlier_claim TestPairCommandRefusals/earlier_probe TestPairCommandRefusals/earlier_idle
        TestPairCommandRefusals/changed_source TestPairCommandRefusals/other_branch TestPairCommandRefusals/canceled TestPairCommandRefusals/failed_stage
        TestPairCommandRefusals/changed_while_staging TestPairCommandRefusals/used_while_staging TestPairCommandCancel TestPairCommandCancel/canceled
        TestPairCommandCancel/deadline TestPairCommandCancel/lost_output TestPairOutput TestPairLaunchPolicy TestPairedValue TestPairServe
        TestPairServeRequests TestPairServeReplay TestPairServeFailures TestPairServeFailures/failed_read TestPairServeFailures/changed_before_visit
        TestPairServeFailures/changed_during_visit TestPairServeFailures/deadline TestPairServeFailures/canceled TestPairServePublication
        TestPairServePublication/short TestPairServePublication/failed TestPairServePublication/changed TestPairServePublication/closed_port
        TestPairServePublication/stale_route TestPairServePublication/crossed_routes TestPairTrial TestPairTrialRefusals TestPairTrialRefusals/same_project
        TestPairTrialRefusals/crossed_states TestPairTrialRefusals/same_port TestPairTrialRefusals/earlier_trial TestPairTrialRefusals/shared_state
        TestPairTrialRefusals/no_kernel TestPairTrialRefusals/wrong_kernel TestPairTrialRefusals/wrong_bundle TestPairTrialRefusals/bundle_in_state
        TestPairTrialRefusals/busy_first_port TestPairTrialRefusals/busy_second_port TestPairTrialRefusals/failed_second_port
        TestPairTrialRefusals/changed_while_binding TestPairTrialRefusals/shared_while_binding TestPairTrialRefusals/canceled TestPairTrialGuestFailures TestPairTrialGuestFailures/one_job
        TestPairTrialGuestFailures/unclean_create TestPairTrialGuestFailures/replaced_disk TestPairTrialGuestFailures/unwritten_disk
        TestPairTrialGuestFailures/unclean_resume TestPairTrialGuestFailures/one_job_after_restart TestPairTrialGuestFailures/crossed_value
        TestPairTrialGuestFailures/stale_challenge TestPairTrialGuestFailures/lost_job TestPairTrialGuestFailures/lost_reply
        TestPairTrialGuestFailures/unclean_end TestPairTrialInterrupted TestPairTrialInterrupted/canceled_boot TestPairTrialInterrupted/suspended_boot
        TestPairTrialInterrupted/lost_port TestPairTrialInterrupted/expired_visits TestPairTrialInterrupted/changed_checkout
        TestPairTrialInterrupted/replaced_claim TestPairTrialInterrupted/other_trial TestPairTrialInterrupted/shared_state TestPairTrialInterrupted/shared_journal TestPairClaim
        TestPairIdleCommand TestPairIdleCommand/verified TestPairIdleCommand/failed TestPairIdleCommand/extra_output TestPairIdleCommand/no_result
        TestPairIdleCommand/other_result TestPairIdleCommand/two_urls TestPairIdleCommand/first_path_again TestPairIdleCommand/second_path_again TestPairIdleCommand/older_helper
        TestPairIdleServe TestPairIdleServeEarly TestPairIdleServeReplay TestPairIdleServeFailures TestPairIdleServeFailures/first_read
        TestPairIdleServeFailures/failed_sleep TestPairIdleServeFailures/job_after_sleep TestPairIdleServeFailures/failed_advance TestPairIdleServeFailures/second_read
        TestPairIdleServeFailures/failed_wake TestPairIdleServeFailures/no_job_after_wake TestPairIdleServeFailures/slow_wake TestPairIdleServeFailures/changed_value
        TestPairIdleServeFailures/failed_stop TestPairIdleServeFailures/job_after_stop TestPairIdleServeFailures/waiting_visit
        TestPairIdleServeAsleep TestPairIdleServeAsleep/changed TestPairIdleServeAsleep/lost_peer TestPairIdleServeAsleep/stopped TestPairIdleServeAsleep/canceled
        TestPairIdleServeCanceled TestPairIdleServeCanceled/before_a_visit TestPairIdleServeCanceled/before_the_sleep TestPairIdleServeCanceled/deadline TestPairIdlePhase
        TestPairIdleTrial TestPairIdleTrialGuestFailures TestPairIdleTrialGuestFailures/one_job TestPairIdleTrialGuestFailures/lost_job TestPairIdleTrialGuestFailures/crossed_value
        TestPairIdleTrialGuestFailures/stale_challenge TestPairIdleTrialGuestFailures/job_after_sleep TestPairIdleTrialGuestFailures/lost_in_wake
        TestPairIdleTrialGuestFailures/no_job_after_wake TestPairIdleTrialGuestFailures/value_after_wake TestPairIdleTrialGuestFailures/unclean_end
        TestPairIdleTrialInterrupted TestPairIdleTrialInterrupted/canceled TestPairIdleTrialInterrupted/expired_visits TestPairIdleTrialInterrupted/suspended
        TestPairIdleTrialInterrupted/lost_port TestPairIdleTrialInterrupted/changed_checkout
        TestPairReopenCommand TestPairReopenCommand/verified TestPairReopenCommand/failed TestPairReopenCommand/killed TestPairReopenCommand/extra_output
        TestPairReopenCommand/diagnostics TestPairReopenCommand/no_result TestPairReopenCommand/trial_result TestPairReopenCommand/result_only
        TestPairReopenCommand/refused TestPairReopenCommand/older_helper TestPairReopenCommand/changed TestPairReopenCommand/changed_and_failed
        TestPairReopenCommand/replaced_receipt TestPairReopenCommand/restored_receipt TestPairReopenCommand/changed_after_urls
        TestPairReopenCommand/next_reader TestPairReopenCommand/canceled TestPairReopenCommandRefusals TestPairReopenCommandRefusals/unused
        TestPairReopenCommandRefusals/swapped TestPairReopenCommandRefusals/one_claim TestPairReopenCommandRefusals/unfinished
        TestPairReopenCommandRefusals/pending TestPairReopenCommandRefusals/changed_disk TestPairReopenCommandRefusals/locked
        TestPairReopenCommandRefusals/changed_source TestPairReopenCommandRefusals/bundle_in_state TestPairReopenCommandRefusals/canceled
        TestPairReopenCommandRefusals/failed_stage TestPairReopenCommandRefusals/oversized_disk
        TestPairReopenCommandRefusals/replaced_while_staging TestPairReopen TestPairReopen/plain
        TestPairReopen/idle TestPairReopenRefusals TestPairReopenRefusals/inputs TestPairReopenRefusals/files_plain TestPairReopenRefusals/files_idle
        TestPairReopenRefusals/claims TestPairReopenRefusals/receipts TestPairReopenRefusals/records TestPairReopenRefusals/lock TestPairReopenRefusals/ports
        TestPairReopenRefusals/canceled TestPairReopenGuestFailures TestPairReopenGuestFailures/one_job TestPairReopenGuestFailures/crossed_value
        TestPairReopenGuestFailures/stale_challenge TestPairReopenGuestFailures/lost_job TestPairReopenGuestFailures/lost_reply
        TestPairReopenGuestFailures/unclean_end TestPairReopenGuestFailures/unwritten_copy TestPairReopenGuestFailures/replaced_copy
        TestPairReopenGuestFailures/other_value TestPairReopenInterrupted TestPairReopenInterrupted/canceled_boot TestPairReopenInterrupted/canceled_visits
        TestPairReopenInterrupted/expired_visits TestPairReopenInterrupted/suspended TestPairReopenInterrupted/lost_port
        TestPairReopenInterrupted/replaced_disk TestPairReopenInterrupted/replaced_receipt TestPairReopenInterrupted/changed_checkout
        TestPairReopenInterrupted/pending_update TestPairReopenPhase
        TestPairDemandCommand TestPairDemandCommand/verified TestPairDemandCommand/failed TestPairDemandCommand/extra_output
        TestPairDemandCommand/diagnostics TestPairDemandCommand/no_result TestPairDemandCommand/other_number TestPairDemandCommand/reopen_result
        TestPairDemandCommand/result_only TestPairDemandCommand/older_helper TestPairDemandCommand/changed TestPairDemandCommand/changed_while_waiting
        TestPairDemandCommand/canceled TestPairDemandVisits TestPairDemandServe TestPairDemandServe/0 TestPairDemandServe/1 TestPairDemandServe/1_1
        TestPairDemandServe/1_0 TestPairDemandServe/0_1_0 TestPairDemandServe/1_1_0_1 TestPairDemandRequests TestPairDemandAdmission
        TestPairDemandBlockedReply TestPairDemandBlockedReply/first TestPairDemandBlockedReply/second TestPairDemandUnsentReply TestPairDemandUnsentReply/failed
        TestPairDemandUnsentReply/short TestPairDemandUnsentReply/short_without_an_error TestPairDemandUnsentReply/late_error
        TestPairDemandUnsentReply/canceled TestPairDemandUnsentReply/canceled_after_the_write
        TestPairDemandBusy TestPairDemandBusy/1 TestPairDemandBusy/4 TestPairDemandFailures TestPairDemandFailures/failed_boot
        TestPairDemandFailures/changed_before_visit TestPairDemandFailures/changed_during_visit TestPairDemandFailures/deadline
        TestPairDemandFailures/canceled_while_idle TestPairDemandFailures/canceled_during_visit TestPairDemandFailures/lost_client
        TestPairDemandPublication TestPairDemandPublication/short TestPairDemandPublication/failed TestPairDemandPublication/changed
        TestPairDemandPublication/closed_port TestPairDemandPublication/stale_route TestPairDemand TestPairDemand/plain TestPairDemand/idle
        TestPairDemandRefusals TestPairDemandGuestFailures TestPairDemandGuestFailures/one_job TestPairDemandGuestFailures/crossed_value
        TestPairDemandGuestFailures/stale_challenge TestPairDemandGuestFailures/lost_job TestPairDemandGuestFailures/lost_reply
        TestPairDemandGuestFailures/unclean_end TestPairDemandGuestFailures/unwritten_copy TestPairDemandGuestFailures/replaced_copy
        TestPairDemandGuestFailures/other_value TestPairDemandInterrupted TestPairDemandInterrupted/canceled_boot
        TestPairDemandInterrupted/canceled_while_idle TestPairDemandInterrupted/deadline TestPairDemandInterrupted/suspended
        TestPairDemandInterrupted/lost_port TestPairDemandInterrupted/replaced_disk TestPairDemandInterrupted/changed_checkout
        TestPairDemandInterrupted/pending_update
        TestPairDemandCommand/warm_result TestPairWarmCommand TestPairWarmCommand/verified TestPairWarmCommand/failed TestPairWarmCommand/extra_output
        TestPairWarmCommand/diagnostics TestPairWarmCommand/no_result TestPairWarmCommand/other_number TestPairWarmCommand/serve_result
        TestPairWarmCommand/result_only TestPairWarmCommand/older_helper TestPairWarmCommand/changed TestPairWarmCommand/changed_while_waiting
        TestPairWarmCommand/canceled TestPairWarmResult TestPairWarmLimits TestPairWarmPhase TestPairWarmProfile TestPairWarmSteps TestPairWarmCutoff
        TestPairWarmCutoff/in_time TestPairWarmCutoff/idle TestPairWarmCutoff/old TestPairWarmLateOwner TestPairWarmLateOwner/idle
        TestPairWarmLateOwner/old TestPairWarmBlockedReply TestPairWarmBlockedReply/first TestPairWarmBlockedReply/second TestPairWarmUnsentReply
        TestPairWarmUnsentReply/failed TestPairWarmUnsentReply/short TestPairWarmUnsentReply/canceled TestPairWarmLastVisit TestPairWarmChecks
        TestPairWarmChecks/source_before_a_later_visit TestPairWarmChecks/first_value_of_a_later_visit
        TestPairWarmChecks/second_value_of_a_later_visit TestPairWarmChecks/source_after_a_later_visit TestPairWarmChecks/jobs_of_an_idle_guest
        TestPairWarmChecks/source_of_an_idle_guest TestPairWarmChecks/spare_read TestPairWarmChecks/last_spare_read
        TestPairWarmChecks/jobs_after_the_spare_reads TestPairWarmChecks/source_after_the_spare_reads TestPairWarmEnded
        TestPairWarmEnded/lost_while_idle TestPairWarmEnded/canceled_while_idle TestPairWarmEnded/lost_during_a_visit
        TestPairWarmEnded/canceled_during_a_visit TestPairWarmEnded/deadline_during_a_visit TestPairWarmRetirement TestPairWarmRetirement/clean_end
        TestPairWarmRetirement/unclean_end TestPairWarm TestPairWarm/plain TestPairWarm/idle TestPairWarmOldGuest TestPairWarmRefusals
        TestPairWarmGuestFailures TestPairWarmGuestFailures/first_value TestPairWarmGuestFailures/later_value
        TestPairWarmGuestFailures/later_challenge TestPairWarmGuestFailures/later_job TestPairWarmGuestFailures/later_reply
        TestPairWarmGuestFailures/spare_read TestPairWarmGuestFailures/unclean_end TestPairWarmGuestFailures/unwritten_copy
        TestPairWarmGuestFailures/replaced_copy TestPairWarmGuestFailures/lost_guest TestPairWarmInterrupted TestPairWarmInterrupted/canceled
        TestPairWarmInterrupted/expired_visits TestPairWarmInterrupted/suspended TestPairWarmInterrupted/lost_port
        TestPairWarmInterrupted/replaced_disk TestPairWarmInterrupted/changed_checkout
        TestPairSaveCommand TestPairSaveCommand/verified TestPairSaveCommand/failed TestPairSaveCommand/killed
        TestPairSaveCommand/no_result TestPairSaveCommand/unfinished_line TestPairSaveCommand/extra_output TestPairSaveCommand/second_result
        TestPairSaveCommand/diagnostics TestPairSaveCommand/urls TestPairSaveCommand/trial_result TestPairSaveCommand/refused
        TestPairSaveCommand/older_helper TestPairSaveCommand/claimed_then_refused TestPairSaveCommand/confirmed TestPairSaveCommand/unprinted
        TestPairSaveCommand/canceled_before_claim TestPairSaveCommand/canceled TestPairSaveCommand/deadline
        TestPairSaveHelper TestPairSaveReads TestPairSaveReads/verified TestPairSaveReads/changed_before_the_first
        TestPairSaveReads/failed_first TestPairSaveReads/changed_after_the_first TestPairSaveReads/changed_before_the_second
        TestPairSaveReads/failed_second TestPairSaveReads/changed_after_the_second TestPairSaveReads/canceled TestPairSave
        TestPairSaveRefusals TestPairSaveRefusals/earlier_trial TestPairSaveRefusals/wrong_bundle TestPairSaveRefusals/busy_first_port
        TestPairSaveRefusals/busy_second_port TestPairSaveRefusals/changed_while_binding TestPairSaveRefusals/canceled
        TestPairSaveGuestFailures TestPairSaveGuestFailures/first_value TestPairSaveGuestFailures/second_value
        TestPairSaveGuestFailures/second_challenge TestPairSaveGuestFailures/lost_job TestPairSaveGuestFailures/lost_second_reply
        TestPairSaveGuestFailures/unclean_end TestPairSaveGuestFailures/unwritten_disk TestPairSaveInterrupted
        TestPairSaveInterrupted/canceled TestPairSaveInterrupted/lost_port TestPairSaveInterrupted/changed_checkout
        TestPairVerifyCommand TestPairVerifyCommand/verified TestPairVerifyCommand/failed TestPairVerifyCommand/killed
        TestPairVerifyCommand/no_result TestPairVerifyCommand/unfinished_line TestPairVerifyCommand/extra_output
        TestPairVerifyCommand/second_result TestPairVerifyCommand/diagnostics TestPairVerifyCommand/urls
        TestPairVerifyCommand/save_result TestPairVerifyCommand/refused TestPairVerifyCommand/older_helper
        TestPairVerifyCommand/changed TestPairVerifyCommand/changed_and_failed TestPairVerifyCommand/replaced_receipt
        TestPairVerifyCommand/confirmed TestPairVerifyCommand/unprinted TestPairVerifyCommand/canceled_print
        TestPairVerifyCommand/kept_copy TestPairVerifyCommand/canceled
        TestPairVerifyCommand/deadline TestPairVerifyCommandRefusals TestPairVerifyCommandRefusals/unused
        TestPairVerifyCommandRefusals/swapped TestPairVerifyCommandRefusals/unfinished TestPairVerifyCommandRefusals/pending
        TestPairVerifyCommandRefusals/changed_disk TestPairVerifyCommandRefusals/locked TestPairVerifyHelper TestPairVerify
        TestPairVerify/saved TestPairVerify/idle TestPairVerifyRefusals TestPairVerifyRefusals/unused
        TestPairVerifyRefusals/swapped TestPairVerifyRefusals/wrong_bundle TestPairVerifyRefusals/unfinished
        TestPairVerifyRefusals/changed_disk TestPairVerifyRefusals/locked TestPairVerifyRefusals/busy_first_port
        TestPairVerifyRefusals/busy_second_port TestPairVerifyGuestFailures TestPairVerifyGuestFailures/one_job
        TestPairVerifyGuestFailures/first_value TestPairVerifyGuestFailures/second_value
        TestPairVerifyGuestFailures/second_challenge TestPairVerifyGuestFailures/lost_job
        TestPairVerifyGuestFailures/lost_second_reply TestPairVerifyGuestFailures/unclean_end
        TestPairVerifyGuestFailures/unwritten_copy TestPairVerifyGuestFailures/replaced_copy
        TestPairVerifyGuestFailures/other_value TestPairVerifyInterrupted TestPairVerifyInterrupted/canceled
        TestPairVerifyInterrupted/lost_port TestPairVerifyInterrupted/suspended TestPairVerifyInterrupted/replaced_disk
        TestPairVerifyInterrupted/replaced_receipt TestPairVerifyInterrupted/changed_checkout
        TestJobImage TestJobImage/valid TestJobImage/entrypoint TestJobImage/program TestJobImage/extra TestJobImage/missing TestJobImage/config
        TestJobImage/layer TestJobImage/api_as_job TestJobImage/job_as_api TestGuestJob TestGuestJob/exit TestGuestJob/changed_image
        TestGuestJob/canceled TestGuestJob/lost_helper
        TestJobEndpointDirectory TestJobEndpointRemove TestJobEndpointRemove/unchanged TestJobEndpointRemove/socket_removed
        TestJobEndpointRemove/directory_removed TestJobEndpointRemove/other_socket TestJobEndpointRemove/other_file TestJobEndpointRemove/extra_file
        TestJobEndpointRemove/other_directory TestJobEndpointServe TestJobEndpointServe/canceled TestJobEndpointServe/canceled_before
        TestJobEndpointServe/unused TestJobEndpointServe/unpublished TestJobEndpointServe/busy_name TestJobEndpointServe/other_requests
        TestJobEndpointServe/silent_clients TestJobEndpointServe/long_header
        TestJobCommand TestJobCommand/delivered TestJobCommand/no_result TestJobCommand/failed TestJobCommand/refused_after_url TestJobCommand/unused
        TestJobCommand/unused_with_result TestJobCommand/unused_without_failure TestJobCommand/extra_output TestJobCommand/long_output
        TestJobCommand/diagnostics TestJobCommand/killed TestJobCommand/killed_after_result TestJobCommand/result_only TestJobCommand/no_socket
        TestJobCommand/other_socket TestJobCommand/silent TestJobCommand/refused TestJobCommand/older_helper
        TestJobCommandReplaced TestJobCommandReplaced/delivered TestJobCommandReplaced/failed TestJobCommandStopped TestJobCommandStopped/canceled
        TestJobCommandStopped/deadline TestJobCommandStopped/lost_output TestJobCommandStopped/blocked_output TestJobCommandStopped/ignored_interrupt
        TestJobCommandRefusals TestJobCommandRefusals/relative_bundle TestJobCommandRefusals/unclean_bundle TestJobCommandRefusals/relative_inputs
        TestJobCommandRefusals/unclean_inputs TestJobCommandRefusals/missing_bundle TestJobCommandRefusals/canceled TestJobCommandRefusals/failed_stage
        TestJobHelper TestJobHelper/arguments TestJobHelper/inputs TestJobHelper/changed_files TestJobHelper/no_owner TestJobHelper/used_endpoint
        TestJobHelper/lost_owner TestJobHelper/interrupted
        TestJobRecord TestJobEndpointServe/early_client TestJobEndpointServe/refused_client
        TestJobCommandIdentity TestJobCommandIdentity/copy TestJobCommandIdentity/copy_file TestJobCommandIdentity/copy_extra TestJobCommandIdentity/boot
        TestJobCommandIdentity/boot_file TestJobCommandIdentity/boot_extra TestJobCommandIdentity/moved_file TestJobCommandIdentity/delivered
        TestJobCommandIdentity/executable TestJobCommandIdentity/executable_content TestJobCommandIdentity/copy_before_start
        TestJobCommandHandoff TestJobCommandHandoff/replaced_socket TestJobCommandHandoff/replaced_endpoint TestJobCommandHandoff/replaced_boot
        TestJobCommandHandoff/replaced_boot_file TestJobCommandHandoff/replaced_copy_file TestJobCommandHandoff/lost_socket
        TestJobCommandHandoff/killed_before TestJobCommandHandoff/bad_record TestJobCommandStopped/canceled_output
        TestJobCommandBudget TestJobCommandBudget/canceled_before TestJobCommandBudget/canceled_stage TestJobCommandBudget/stage_deadline
        TestJobCommandBudget/helper_deadline TestJobCommandBudget/handoff_deadline TestJobCommandBudget/ended_preparation
        TestJobFilesRemove TestJobFilesRemove/unchanged TestJobFilesRemove/directory_removed TestJobFilesRemove/file_removed TestJobFilesRemove/folder_removed
        TestJobFilesRemove/other_file TestJobFilesRemove/other_part TestJobFilesRemove/other_folder TestJobFilesRemove/linked_folder
        TestJobFilesRemove/extra_file TestJobFilesRemove/moved_file TestJobFilesRemove/moved_directory TestJobFilesRemove/other_directory
        TestJobFilesRemove/file_for_directory TestJobFilesStart TestJobFilesStart/unchanged TestJobFilesStart/program TestJobFilesStart/program_content
        TestJobFilesStart/other_content TestJobFilesStart/directory TestJobFilesStart/late_change TestJobFilesStart/late_directory TestJobFilesOpen TestJobCopySource
        TestGuestProbeFile TestGuestProbeFile/limit TestGuestProbeFile/grown TestGuestProbeFile/grown_late TestGuestProbeFile/mode TestGuestProbeFile/template
        TestJobHelper/no_handoff TestJobHelper/not_admitted TestJobHelper/replaced_boot TestJobArchive
        TestJobBootIdentity TestJobBootIdentity/directory TestJobBootIdentity/launcher TestJobBootIdentity/launcher_content TestJobBootIdentity/kernel
        TestJobBootIdentity/archive TestJobBootIdentity/discard TestJobBootIdentity/late TestJobBootIdentity/late_content TestJobBootIdentity/canceled_before
        TestJobHelper/hello_inputs TestHelloFiles TestHelloFiles/valid TestHelloFiles/missing TestHelloFiles/changed TestHelloFiles/longer TestHelloFiles/empty
        TestHelloFiles/large TestHelloFiles/link TestHelloFiles/pipe TestHelloFiles/directory TestHelloFiles/linked_parent
        TestHelloFiles/relative TestHelloFiles/unclean TestHelloFiles/grown TestHelloFiles/grown_late TestHelloFiles/limit
        TestHelloFiles/canceled TestHelloImage TestHelloImage/manifest TestHelloImage/job
        TestHelloCommand TestHelloCommand/delivered TestHelloCommand/older_helper TestHelloCommand/no_blobs TestHelloCommand/relative_blobs
        TestHelloCommand/unclean_blobs TestHelloCommand/option_blobs TestGuestHello TestGuestHello/exit TestGuestHello/nonzero TestGuestHello/two
        TestGuestHello/silent TestGuestHello/text TestGuestHello/no_interpreter TestGuestHello/other_arch TestGuestHello/crash
        TestGuestHello/other_image TestGuestHello/canceled TestGuestHello/endless' \
        -race -timeout 20m -tags enginevm ./internal/engine/apple
    fi
    exit 0
    ;;
esac

go vet ./...
GOOS=windows go vet ./...
go test -timeout 30m ./...
case ${1:-} in
  --macos)
    require swift
    swift build --package-path desktop/macos
    set -- --package-path desktop/macos
    # The standalone Command Line Tools place TestingMacros in a subdirectory.
    clt=/Library/Developer/CommandLineTools
    plugins=$clt/usr/lib/swift/host/plugins/testing
    if [ "$(xcode-select -p)" = "$clt" ] && [ -f "$plugins/libTestingMacros.dylib" ]; then
      set -- "$@" -Xswiftc -plugin-path -Xswiftc "$plugins"
    fi
    swift test "$@"
    ;;
  --live)
    require docker
    docker compose version
    # Only run disposable integration cases, never the whole live suite.
    export STACKFORK_LIVE=1
    for name in TestLiveDashboardProxyIntegration TestLiveIdleWake TestLiveHostIdleWake; do
      run_cases "$name" -timeout 10m ./internal/cli -run "^$name$"
    done
    ;;
esac

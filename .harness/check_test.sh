#!/bin/sh
# Exercise refusals without changing the caller's index or running hooks.
set -eu
cd "$(dirname "$0")/.."
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
mkdir "$scratch/.harness"
cp .harness/check.sh "$scratch/.harness/check.sh"
cd "$scratch"
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE STACKFORK_CHECK_BASE
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
git init -q -b main
fixture_git() {
  git -c core.hooksPath=/dev/null -c user.name=Fixture -c user.email=fixture@example.invalid "$@"
}
fixture_git add .harness/check.sh
fixture_git commit -qm base
git branch base
expect_error() {
  if STACKFORK_CHECK_BASE=base sh .harness/check.sh --preflight >out 2>&1; then
    echo "$1 unexpectedly passed" >&2
    exit 1
  fi
  /usr/bin/grep -q "$2" out || { echo "Unexpected result for $1" >&2; cat out >&2; exit 1; }
}
# A clean branch must reach tool discovery. Hide all tools except the
# utilities the report check needs, regardless of the machine's PATH.
mkdir bin
for tool in sh dirname git bash; do ln -s "$(command -v "$tool")" "bin/$tool"; done
(export PATH="$scratch/bin"; expect_error clean "Install actionlint")
fixture_git checkout -qb side
mkdir .harness-run
touch .harness-run/report
fixture_git add -f .harness-run/report
expect_error staged 'Remove local reports'
fixture_git commit -qm report
fixture_git rm -q .harness-run/report
fixture_git commit -qm removed
expect_error removed 'Remove local reports'
fixture_git checkout -q main
fixture_git merge --no-ff -qm merge side
expect_error merged 'Remove local reports'

export STACKFORK_CHECK_BASE=HEAD
# Stub the tools after preflight's git checks. Never boot a VM, invoke
# Docker or depend on the workstation's installed Go version here.
for tool in actionlint gitleaks node docker docker-compose; do
  printf '#!/bin/sh\nexit 0\n' >"bin/$tool"
  chmod +x "bin/$tool"
done
# The stub prints these names and the --engine-vm refusals omit each one.
export WARM_CASES='TestStatusCreateHelper/passed/serve_owned_warm TestStatusCreateHelper/passed/serve_owned_warm_lost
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
  TestStatusWarmVM TestStatusWarmVM/owner TestStatusWarmVM/CLI'
# The same for the tests of two projects in one guest.
export PAIR_CASES='TestPairCommand TestPairCommand/verified TestPairCommand/split_lines TestPairCommand/no_result TestPairCommand/failed TestPairCommand/killed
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
  TestPairWarmCutoff/in_time TestPairWarmCutoff/idle TestPairWarmCutoff/old TestPairWarmLateOwner TestPairWarmLateOwner/idle TestPairWarmLateOwner/old
  TestPairWarmBlockedReply TestPairWarmBlockedReply/first TestPairWarmBlockedReply/second TestPairWarmUnsentReply TestPairWarmUnsentReply/failed
  TestPairWarmUnsentReply/short TestPairWarmUnsentReply/canceled TestPairWarmLastVisit TestPairWarmChecks
  TestPairWarmChecks/source_before_a_later_visit TestPairWarmChecks/first_value_of_a_later_visit TestPairWarmChecks/second_value_of_a_later_visit
  TestPairWarmChecks/source_after_a_later_visit TestPairWarmChecks/jobs_of_an_idle_guest TestPairWarmChecks/source_of_an_idle_guest
  TestPairWarmChecks/spare_read TestPairWarmChecks/last_spare_read TestPairWarmChecks/jobs_after_the_spare_reads
  TestPairWarmChecks/source_after_the_spare_reads TestPairWarmEnded TestPairWarmEnded/lost_while_idle TestPairWarmEnded/canceled_while_idle
  TestPairWarmEnded/lost_during_a_visit TestPairWarmEnded/canceled_during_a_visit TestPairWarmEnded/deadline_during_a_visit TestPairWarmRetirement
  TestPairWarmRetirement/clean_end TestPairWarmRetirement/unclean_end TestPairWarm TestPairWarm/plain TestPairWarm/idle TestPairWarmOldGuest
  TestPairWarmRefusals TestPairWarmGuestFailures TestPairWarmGuestFailures/first_value TestPairWarmGuestFailures/later_value
  TestPairWarmGuestFailures/later_challenge TestPairWarmGuestFailures/later_job TestPairWarmGuestFailures/later_reply
  TestPairWarmGuestFailures/spare_read TestPairWarmGuestFailures/unclean_end TestPairWarmGuestFailures/unwritten_copy
  TestPairWarmGuestFailures/replaced_copy TestPairWarmGuestFailures/lost_guest TestPairWarmInterrupted TestPairWarmInterrupted/canceled
  TestPairWarmInterrupted/expired_visits TestPairWarmInterrupted/suspended TestPairWarmInterrupted/lost_port TestPairWarmInterrupted/replaced_disk
  TestPairWarmInterrupted/changed_checkout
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
  TestPairVerifyInterrupted/replaced_receipt TestPairVerifyInterrupted/changed_checkout'
# The same for the one-shot job: its exchange on the host, its guest boots and
# the Docker client.
export JOB_EXCHANGE_CASES='TestJobExchange TestJobExchange/output TestJobExchange/limit TestJobExchange/silent TestJobRequestRefusals TestJobRequestRefusals/image
  TestJobRequestRefusals/key TestJobRequestRefusals/bytes TestJobReplyRefusals TestJobReplyRefusals/version TestJobReplyRefusals/exit
  TestJobReplyRefusals/reserved TestJobReplyRefusals/split TestJobReplyRefusals/length TestJobReplyRefusals/stdout TestJobReplyRefusals/stderr
  TestJobReplyRefusals/mac TestJobReplyRefusals/truncated TestJobReplyRefusals/empty TestJobReplyRefusals/replayed TestJobInterrupted
  TestJobInterrupted/failed_run TestJobInterrupted/large_output TestJobInterrupted/canceled TestJobInterrupted/extra_input'
export JOB_VM_CASES='TestJobImage TestJobImage/valid TestJobImage/entrypoint TestJobImage/program TestJobImage/extra TestJobImage/missing TestJobImage/config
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
  TestGuestHello/other_image TestGuestHello/canceled TestGuestHello/endless'
export JOB_CLI_CASES='TestDockerGuestJob TestDockerGuestJob/exit TestDockerGuestJob/changed_image TestDockerGuestJob/killed_client
  TestDockerJobEndpoint TestDockerJobEndpoint/delivered TestDockerJobEndpoint/failed TestDockerJobEndpoint/canceled TestDockerJobEndpoint/stopped_client
  TestDockerJobDiagnostics TestDockerJobDiagnostics/requests TestDockerJobDiagnostics/output TestDockerJobDiagnostics/refusal
  TestDockerJobDiagnostics/owner TestDockerJobDiagnostics/client TestDockerJobDiagnostics/cli TestDockerJobDiagnostics/cli_output'
export COMPOSE_SERVER_CASES='TestComposeJobServer TestComposeJobServer/success TestComposeJobServer/nonzero TestComposeJobServer/refused TestComposeJobServer/once TestComposeJobServer/canceled TestComposeJobServer/invalid'
export JOB_COMMAND_CASES='TestEngineArguments TestEngineHelp TestEngineDiagnostics TestEngineDiagnostics/stdout TestEngineDiagnostics/stderr TestEngineDiagnostics/code'
export JOB_BUILT_CASES='TestBuiltDockerJob TestBuiltDockerJob/refused TestBuiltDockerJob/exit TestBuiltDockerJob/wrong_image TestBuiltDockerJob/interrupted_idle
  TestBuiltDockerJob/interrupted TestBuiltDockerJob/killed_client TestBuiltDockerJob/killed_helper TestBuiltDockerJob/killed_cli
  TestBuiltDockerJob/replaced_socket TestBuiltDockerJob/replaced_copy TestBuiltDockerJob/replaced_boot'
export HELLO_BUILT_CASES='TestBuiltDockerHello TestBuiltDockerHello/refused TestBuiltDockerHello/exit TestBuiltDockerHello/wrong_request
  TestBuiltDockerHello/failed_exec TestBuiltDockerHello/interrupted TestBuiltDockerHello/killed_client'
mkdir -p scripts
touch install.sh scripts/build-macos-app.sh
cat >bin/go <<'STUB'
#!/bin/sh
# Only the VM package gets 20 minutes.
case "$*" in
  'test -v -count=1 -race -timeout 20m -tags enginevm ./internal/engine/apple') ;;
  *' -timeout 20m '*|*' -tags enginevm '*)
    echo "Unexpected package timeout: $*"
    exit 1 ;;
esac
case "$*" in
  'env GOHOSTOS')
    [ "$CASE" != no-host ] || exit 1
    [ "$CASE" = other-os ] && echo linux || echo darwin ;;
  'env GOHOSTARCH') [ "$CASE" = other-arch ] && echo amd64 || echo arm64 ;;
  # This one comes before the pattern for the other client tests.
  'test -v -count=1 -race -tags enginecli -run ^TestComposeJobServer$ ./internal/engine/apple')
    echo run >>compose-server
    for name in $COMPOSE_SERVER_CASES; do
      [ "$OMIT" = "$name" ] || echo "--- PASS: $name (0s)"
    done
    case "$CASE" in
      server-skip) echo '    --- SKIP: TestComposeJobServer/unused (0s)' ;;
      server-fail) exit 1 ;;
    esac ;;
  *' -tags enginecli '*)
    for name in TestDockerClient TestDockerList TestComposePS TestDockerLaunch TestDockerJob TestDockerJob/success TestDockerJob/nonzero TestDockerJob/silent TestDockerJob/refused TestDockerJob/failure TestDockerJob/killed TestDockerHello TestDockerHello/success TestDockerHello/refused TestDockerComposeJob TestDockerComposeJob/success TestDockerComposeJob/nonzero TestDockerComposeJob/large TestDockerComposeJob/silent TestDockerComposeJob/refused TestDockerComposeJob/failure TestDockerComposeJob/interrupted TestDockerComposeJob/killed TestDockerComposeJob/owners TestDockerComposeTerminal TestDockerComposeTerminal/finished TestDockerComposeTerminal/interrupted TestEngineInventory; do
      [ "$OMIT" = "$name" ] || echo "--- PASS: $name (0s)"
    done
    case "$CASE" in
      skip) echo '--- SKIP: TestUnavailable (0s)' ;;
      fail) exit 1 ;;
    esac ;;
  'test -v -count=1 -race -timeout 15m -tags enginevm,enginecli -run ^(TestDormantView|TestPairDiskAdmission|TestReadSession|TestReadRenewal|TestPreparedCheckouts)$ ./internal/engine/apple')
    [ "$OMIT" = TestDormantView ] || echo '--- PASS: TestDormantView (0s)'
    [ "$OMIT" = TestPairDiskAdmission ] || echo '--- PASS: TestPairDiskAdmission (0s)'
    [ "$OMIT" = TestReadSession ] || echo '--- PASS: TestReadSession (0s)'
    [ "$OMIT" = TestReadRenewal ] || echo '--- PASS: TestReadRenewal (0s)'
    echo '--- PASS: TestPreparedCheckouts (0s)'
    for sub in main stable stable/recovery probe cycle cycle/before-arm cycle/resume cycle/stop cycle/changed cycle/handoff cycle/handoff-recover cycle/read-admission cycle/handoff-reads cycle/handoff-reads-session cycle/handoff-reads-session-recover cycle/handoff-reads-renew cycle/handoff-reads-renew-stop cycle/handoff-reads-renew-changed cycle/handoff-reads-recover cycle/handoff-reads-stop cycle/loss cycle/loss-stop cycle/phases cycle/repeat cycle/repeat-warm-stop cycle/repeat-stop cycle/repeat-changed cycle/repeat-idle cycle/repeat-active cycle/repeat-idle-stop cycle/repeat-recover cycle/repeat-cancel cycle/repeat-manual cycle/repeat-failed-stop cycle/receipt cycle/checkpoint cycle/handoff-reads-checkpoint cycle/handoff-reads-cancel cycle/warm-admission topic interrupted-write shared-wake interrupted-wake stopped-retry in-place-retry paired paired-volumes; do
      [ "$sub" = "$OMIT" ] || echo "    --- PASS: TestPreparedCheckouts/$sub (0s)"
    done ;;
  'test -v -count=1 -race -timeout 5m -tags enginevm,enginecli -run ^(TestDockerGuestJob|TestDockerJobEndpoint|TestDockerJobDiagnostics)$ ./internal/engine/apple')
    echo job >>guestjob
    for name in $JOB_CLI_CASES; do
      [ "$name" = "$OMIT" ] || echo "--- PASS: $name (0s)"
    done
    case "$CASE" in
      job-skip) echo '--- SKIP: TestUnavailable (0s)' ;;
      job-subtest-skip) echo '    --- SKIP: TestDockerGuestJob/unused (0s)' ;;
      job-fail) echo 'FAIL job fixture'; exit 1 ;;
    esac ;;
  'test -v -count=1 -race -timeout 2m -run ^(TestEngineArguments|TestEngineHelp|TestEngineDiagnostics)$ ./internal/cli')
    echo command >>guestjob
    for name in $JOB_COMMAND_CASES; do
      [ "$name" = "$OMIT" ] || echo "--- PASS: $name (0s)"
    done
    case "$CASE" in
      command-skip) echo '--- SKIP: TestUnavailable (0s)' ;;
      command-subtest-skip) echo '    --- SKIP: TestEngineDiagnostics/unused (0s)' ;;
      command-fail) echo 'FAIL command fixture'; exit 1 ;;
    esac ;;
  'test -v -count=1 -race -timeout 10m -tags enginevm,enginecli -run ^TestBuiltDockerJob$ ./internal/engine/apple')
    echo built >>guestjob
    for name in $JOB_BUILT_CASES; do
      [ "$name" = "$OMIT" ] || echo "--- PASS: $name (0s)"
    done
    case "$CASE" in
      built-skip) echo '--- SKIP: TestUnavailable (0s)' ;;
      built-subtest-skip) echo '    --- SKIP: TestBuiltDockerJob/unused (0s)' ;;
      built-fail) echo 'FAIL built fixture'; exit 1 ;;
    esac ;;
  'test -v -count=1 -race -timeout 10m -tags enginevm,enginecli -run ^TestBuiltDockerHello$ ./internal/engine/apple')
    echo hello >>guestjob
    for name in $HELLO_BUILT_CASES; do
      [ "$name" = "$OMIT" ] || echo "--- PASS: $name (0s)"
    done
    case "$CASE" in
      hello-skip) echo '--- SKIP: TestUnavailable (0s)' ;;
      hello-subtest-skip) echo '    --- SKIP: TestBuiltDockerHello/unused (0s)' ;;
      hello-fail) echo 'FAIL hello fixture'; exit 1 ;;
    esac ;;
  'test -v -count=1 -race -timeout 15m -tags enginevm,enginecli,enginehandoff -run ^(TestStandaloneBuildIsolation|TestStandaloneStatusCLI|TestStandaloneIdleCleanup|TestStandaloneIdleCLI|TestStandaloneIdleReadURLCLI|TestStandaloneCheckpointCLI|TestStandaloneRecoveryCLI|TestStandaloneRecoveryReadURLCLI|TestStandalonePairOutput|TestStandalonePairCLI|TestStandalonePairIdleCLI|TestStandalonePairReopenCLI)$ ./internal/engine/apple')
    echo run >>standalone
    [ -z "${STACKFORK_LIVE+set}" ] || exit 1
    for name in TestStandaloneBuildIsolation TestStandaloneStatusCLI TestStandaloneIdleCleanup TestStandaloneIdleCLI TestStandaloneIdleReadURLCLI TestStandaloneCheckpointCLI TestStandaloneRecoveryCLI TestStandaloneRecoveryReadURLCLI TestStandalonePairOutput TestStandalonePairOutput/empty TestStandalonePairOutput/short TestStandalonePairOutput/deadline TestStandalonePairOutput/closed TestStandalonePairOutput/complete TestStandalonePairCLI TestStandalonePairIdleCLI TestStandalonePairReopenCLI TestStandalonePairReopenCLI/plain TestStandalonePairReopenCLI/idle; do
      [ "$name" = "$OMIT" ] || echo "--- PASS: $name (0s)"
    done
    case "$CASE" in
      skip) echo '--- SKIP: TestUnavailable (0s)' ;;
      subtest-skip) echo '    --- SKIP: TestStandaloneIdleCleanup/unused (0s)' ;;
      fail) echo 'FAIL fixture'; exit 1 ;;
    esac ;;
  'test -v -count=1 -race -timeout 15m -tags enginevm,enginecli,enginehandoff -run ^(TestStandalonePairServeCLI)$ ./internal/engine/apple')
    echo serve >>standalone
    [ -z "${STACKFORK_LIVE+set}" ] || exit 1
    for name in TestStandalonePairServeCLI TestStandalonePairServeCLI/plain TestStandalonePairServeCLI/idle; do
      [ "$name" = "$OMIT" ] || echo "--- PASS: $name (0s)"
    done
    case "$CASE" in
      serve-skip) echo '--- SKIP: TestUnavailable (0s)' ;;
      serve-subtest-skip) echo '    --- SKIP: TestStandalonePairServeCLI/unused (0s)' ;;
      serve-fail) echo 'FAIL serve fixture'; exit 1 ;;
    esac ;;
  'test -v -count=1 -race -timeout 15m -tags enginevm,enginecli,enginehandoff -run ^(TestStandalonePairWarmCLI)$ ./internal/engine/apple')
    echo warm >>standalone
    [ -z "${STACKFORK_LIVE+set}" ] || exit 1
    for name in TestStandalonePairWarmCLI TestStandalonePairWarmCLI/plain TestStandalonePairWarmCLI/idle; do
      [ "$name" = "$OMIT" ] || echo "--- PASS: $name (0s)"
    done
    case "$CASE" in
      warm-skip) echo '--- SKIP: TestUnavailable (0s)' ;;
      warm-subtest-skip) echo '    --- SKIP: TestStandalonePairWarmCLI/unused (0s)' ;;
      warm-fail) echo 'FAIL warm fixture'; exit 1 ;;
    esac ;;
  'test -v -count=1 -race -timeout 15m -tags enginevm,enginecli,enginehandoff -run ^(TestStandalonePairSaveCLI)$ ./internal/engine/apple')
    echo save >>standalone
    [ -z "${STACKFORK_LIVE+set}" ] || exit 1
    for name in TestStandalonePairSaveCLI TestStandalonePairSaveCLI/finished TestStandalonePairSaveCLI/unfinished; do
      [ "$name" = "$OMIT" ] || echo "--- PASS: $name (0s)"
    done
    case "$CASE" in
      save-skip) echo '--- SKIP: TestUnavailable (0s)' ;;
      save-subtest-skip) echo '    --- SKIP: TestStandalonePairSaveCLI/unused (0s)' ;;
      save-fail) echo 'FAIL save fixture'; exit 1 ;;
    esac ;;
  'test -v -count=1 -race -timeout 15m -tags enginevm,enginecli,enginehandoff -run ^(TestStandalonePairVerifyCLI)$ ./internal/engine/apple')
    echo verify >>standalone
    [ -z "${STACKFORK_LIVE+set}" ] || exit 1
    for name in TestStandalonePairVerifyCLI TestStandalonePairVerifyCLI/saved TestStandalonePairVerifyCLI/idle; do
      [ "$name" = "$OMIT" ] || echo "--- PASS: $name (0s)"
    done
    case "$CASE" in
      verify-skip) echo '--- SKIP: TestUnavailable (0s)' ;;
      verify-subtest-skip) echo '    --- SKIP: TestStandalonePairVerifyCLI/unused (0s)' ;;
      verify-fail) echo 'FAIL verify fixture'; exit 1 ;;
    esac ;;
  'build -o /dev/null ./internal/engine/buildstatus/testdata/stdio')
    [ "$GOOS/$GOARCH/$CGO_ENABLED" = linux/arm64/0 ] || exit 1
    [ "$CASE" != build-fail ] || exit 1 ;;
  'test -v -count=1 -race ./internal/engine/apple/testdata/status')
    for name in TestSession TestRejectChallenge TestRejectVolume TestRejectedCreate TestRejectOwner TestRejectOwner/uid TestRejectOwner/gid TestSupervisorSession; do
      [ "$name" = "$OMIT" ] || echo "--- PASS: $name (0s)"
    done
    case "$CASE" in
      session-skip) echo '--- SKIP: TestUnavailable (0s)' ;;
      session-fail) exit 1 ;;
    esac ;;
  'test -v -count=1 -race ./internal/engine/apple/testdata/probe')
    for name in $JOB_EXCHANGE_CASES; do
      [ "$name" = "$OMIT" ] || echo "--- PASS: $name (0s)"
    done
    case "$CASE" in
      exchange-skip) echo '--- SKIP: TestUnavailable (0s)' ;;
      exchange-fail) exit 1 ;;
    esac ;;
  'test -v -count=1 -race -timeout 20m -tags enginevm ./internal/engine/apple')
    for name in TestGuestControl TestColdReadiness TestAPILoss TestGuestVolumeRecovery TestPostgresDisk TestPostgresRowDigest TestRetireProjectSeries TestSharedWake TestStatusImage TestStatusImage/valid TestStatusImage/api_as_status TestStatusImage/status_as_api TestGuestBuildStatus TestGuestBuildStatus/create TestGuestBuildStatus/resume TestGuestBuildStatus/restore \
        TestStatusRelay TestStatusRelay/valid TestStatusRelay/stale TestStatusRelay/different TestStatusRelay/truncated TestStatusRelay/padded \
        TestStatusRelay/series TestStatusRelay/owner TestStatusRelay/generation TestStatusRelay/cancel_create \
        TestStatusBundle TestStatusBundle/init TestStatusBundle/launcher TestStatusBundle/status TestStatusBundle/blank \
        TestStatusCreateRefusals TestStatusCreateIdentity TestStatusCreateOnce TestStatusCreateUnfinished \
        TestStatusCreateUnfinished/cancel TestStatusCreateUnfinished/suspend TestStatusCreateUnfinished/changed \
        TestStatusCreateUnfinished/lost_reply TestStatusCreateUnfinished/other_record TestStatusCreateUnfinished/extra_job \
        TestStatusCreateUnfinished/unclean_exit TestStatusCreateUnfinished/unwritten_disk TestStatusCreateUnfinished/replaced_disk \
        TestStatusCreateReservation TestStatusCreateReservation/setup TestStatusCreateReservation/boot \
        TestStatusCreateReservation/late_wait TestStatusCreateReservation/late_close TestStatusCreateReservation/clean_close \
        TestStatusCreateHelper TestStatusCreateHelper/refusals TestStatusCreateHelper/interrupted \
        TestStatusCreateHelper/blocked_output TestStatusCreateHelper/closed_output \
        TestStatusCreateHelper/passed TestStatusCreateHelper/failed \
        TestStatusCreateHelper/passed/read TestStatusCreateHelper/passed/read_refusals \
        TestStatusCreateHelper/passed/read_interrupted TestStatusCreateHelper/failed/read \
        TestStatusCreateHelper/passed/serve_refusals TestStatusCreateHelper/passed/serve_closed_output TestStatusCreateHelper/passed/serve_blocked_output \
        TestStatusCreateHelper/passed/serve_owner TestStatusCreateHelper/passed/serve_owner/no_pipe TestStatusCreateHelper/passed/serve_owner/input \
        TestStatusCreateHelper/passed/serve_owner/waiting TestStatusCreateHelper/passed/serve_owner/data TestStatusCreateHelper/passed/serve_owner/standalone \
        TestStatusCreateHelper/passed/serve_owned_completion TestStatusCreateHelper/passed/serve_owned_visits TestStatusCreateHelper/passed/serve_owned_wait TestStatusCreateHelper/passed/serve_owner_lost_in_a_visit \
        TestStatusCreateHelper/passed/serve_takeover TestStatusCreateHelper/passed/serve_blocked_completion \
        TestStatusReadRoute TestStatusRead TestStatusRead/changed_copy TestStatusRead/unchanged_copy \
        TestStatusReadRefusals TestStatusReadUnfinished TestStatusReadFailures \
        TestStatusReadFailures/cancel TestStatusReadFailures/suspend TestStatusReadFailures/changed_checkout \
        TestStatusReadFailures/replaced_source TestStatusReadFailures/lost_reply TestStatusReadFailures/other_record \
        TestStatusReadFailures/extra_job TestStatusReadFailures/unclean_exit TestStatusReadFailures/replaced_copy \
        TestStatusDemand TestStatusDemandVisits TestStatusDemandRequests TestStatusDemandAdmission TestStatusDemandBusy TestStatusDemandRefusals \
        TestStatusDemandPublication TestStatusDemandPublication/short TestStatusDemandPublication/failed TestStatusDemandPublication/late_error TestStatusDemandTakeover \
        TestStatusDemandFailures TestStatusDemandFailures/deadline TestStatusDemandFailures/cancel_boot TestStatusDemandFailures/lost_port \
        TestStatusDemandFailures/replaced_source TestStatusDemandFailures/changed_between_visits TestStatusDemandFailures/changed_during_boot \
        TestStatusDemandFailures/suspend TestStatusDemandFailures/other_record TestStatusDemandFailures/lost_reply \
        TestStatusDemandReserved TestStatusDemandReserved/disk TestStatusDemandReserved/journal TestStatusDemandCanceled TestStatusDemandCanceled/canceled \
        TestStatusDemandCanceled/expired TestStatusDemandCanceled/failed TestStatusDemandCanceled/written \
        TestStatusDemandWait TestStatusDemandWaitLimit TestStatusDemandWaitRefusals TestStatusDemandWaitRefusals/deadline TestStatusDemandWaitRefusals/expired_before_a_bind TestStatusDemandWaitRefusals/expired_after_a_check \
        TestStatusDemandWaitRefusals/expired_after_a_bind TestStatusDemandWaitRefusals/end_of_the_session TestStatusDemandWaitRefusals/canceled TestStatusDemandWaitRefusals/changed_checkout \
        TestStatusDemandWaitRefusals/changed_after_a_bind TestStatusDemandWaitRefusals/replaced_disk TestStatusDemandWaitRefusals/other_error TestStatusDemandWaitRefusals/listener TestStatusDemandWaitRefusals/late_listener \
        TestStatusDemandReplyDeadline TestStatusDemandReplyDeadline/owner TestStatusDemandReplyDeadline/connection \
        TestStatusDemandBlockedReply TestStatusDemandBlockedReply/verified TestStatusDemandBlockedReply/failed \
        TestStatusDemandFailures/replaced_before_launch TestStatusDemandFailures/replaced_journal TestStatusDemandFailures/replaced_during_boot \
        TestStatusDemandFailures/unclean_exit TestStatusDemandFailures/lost_client TestStatusDemandVM \
        $WARM_CASES $PAIR_CASES $JOB_VM_CASES; do
      [ "$name" = "$OMIT" ] || echo "--- PASS: $name (0s)"
    done
    case "$CASE" in
      vm-skip) echo '--- SKIP: TestUnavailable (0s)' ;;
      vm-subtest-skip) echo '    --- SKIP: TestStatusWarmVM/unused (0s)' ;;
      vm-timeout) echo 'panic: test timed out after 20m0s'; exit 1 ;;
    esac ;;
  *' -run '*)
    [ "$STACKFORK_LIVE" = 1 ] || exit 1
    name="$*"
    name=${name##*^}
    name=${name%?}
    echo "$name" >> live
    echo "--- PASS: $name (0s)" ;;
esac
STUB
chmod +x bin/go
export PATH="$scratch/bin:$PATH"
unset STACKFORK_VM_INPUTS STACKFORK_VM_MKE2FS
sh .harness/check.sh --engine-cli >out
[ "$(cat compose-server)" = run ]
# Every other host keeps its client tests and has no Apple job server.
rm compose-server
for mode in other-os other-arch; do
  CASE=$mode sh .harness/check.sh --engine-cli >out
  grep -q 'PASS: TestEngineInventory ' out
  [ ! -e compose-server ] || { echo "Ran the Apple job server for $mode" >&2; exit 1; }
done
for mode in skip fail server-skip server-fail no-host; do
  if CASE=$mode sh .harness/check.sh --engine-cli >out 2>&1; then
    echo "Accepted $mode" >&2
    exit 1
  fi
done
for name in TestDockerClient TestDockerList TestComposePS TestDockerLaunch TestDockerJob TestDockerJob/success TestDockerJob/nonzero TestDockerJob/silent TestDockerJob/refused TestDockerJob/failure TestDockerJob/killed TestDockerHello TestDockerHello/success TestDockerHello/refused TestDockerComposeJob TestDockerComposeJob/success TestDockerComposeJob/nonzero TestDockerComposeJob/large TestDockerComposeJob/silent TestDockerComposeJob/refused TestDockerComposeJob/failure TestDockerComposeJob/interrupted TestDockerComposeJob/killed TestDockerComposeJob/owners TestDockerComposeTerminal TestDockerComposeTerminal/finished TestDockerComposeTerminal/interrupted TestEngineInventory $COMPOSE_SERVER_CASES; do
  if OMIT="$name" sh .harness/check.sh --engine-cli >out 2>&1; then
    echo "Accepted missing $name" >&2
    exit 1
  fi
  # Match the whole line. The parent name is a prefix of its cases.
  grep -Fqx "Missing passing test $name" out
done
if sh .harness/check.sh --engine-vm >out 2>&1; then exit 1; fi
grep -q STACKFORK_VM_INPUTS out
STACKFORK_VM_INPUTS=. STACKFORK_VM_MKE2FS=/unused sh .harness/check.sh --engine-vm >out
for mode in build-fail session-skip session-fail exchange-skip exchange-fail; do
  if CASE="$mode" STACKFORK_VM_INPUTS=. STACKFORK_VM_MKE2FS=/unused sh .harness/check.sh --engine-vm >out 2>&1; then
    echo "Accepted $mode" >&2
    exit 1
  fi
done
refuse_vm() {
  message=$1
  script=$2
  if CASE="$3" STACKFORK_VM_INPUTS=. STACKFORK_VM_MKE2FS=/unused sh "$script" --engine-vm >out 2>&1; then
    echo "Accepted VM tests with $3" >&2
    exit 1
  fi
  grep -q "$message" out || { echo "Unexpected result for $3" >&2; cat out >&2; exit 1; }
}
# Every required case has passed in these runs.
refuse_vm 'An integration test was skipped' .harness/check.sh vm-skip
refuse_vm 'An integration test was skipped' .harness/check.sh vm-subtest-skip
refuse_vm 'test timed out after 20m0s' .harness/check.sh vm-timeout
# The stub must notice a check that drops or shortens the package timeout.
for timeout in '' '-timeout 15m '; do
  sed "s/-race -timeout 20m -tags enginevm /-race $timeout-tags enginevm /" .harness/check.sh >.harness/changed.sh
  if cmp -s .harness/check.sh .harness/changed.sh; then
    echo "The package timeout did not change" >&2
    exit 1
  fi
  refuse_vm 'Unexpected package timeout' .harness/changed.sh "timeout '$timeout'"
done
rm .harness/changed.sh
for name in TestSession TestRejectChallenge TestRejectVolume TestRejectedCreate TestRejectOwner TestRejectOwner/uid TestRejectOwner/gid TestSupervisorSession \
  TestGuestControl TestPostgresDisk TestPostgresRowDigest TestRetireProjectSeries TestSharedWake TestStatusImage TestStatusImage/valid TestStatusImage/api_as_status TestStatusImage/status_as_api TestGuestBuildStatus TestGuestBuildStatus/create TestGuestBuildStatus/resume TestGuestBuildStatus/restore \
    TestStatusRelay TestStatusRelay/valid TestStatusRelay/stale TestStatusRelay/different TestStatusRelay/truncated TestStatusRelay/padded \
    TestStatusRelay/series TestStatusRelay/owner TestStatusRelay/generation TestStatusRelay/cancel_create \
    TestStatusBundle TestStatusBundle/init TestStatusBundle/launcher TestStatusBundle/status TestStatusBundle/blank \
    TestStatusCreateRefusals TestStatusCreateIdentity TestStatusCreateOnce TestStatusCreateUnfinished \
    TestStatusCreateUnfinished/cancel TestStatusCreateUnfinished/suspend TestStatusCreateUnfinished/changed \
    TestStatusCreateUnfinished/lost_reply TestStatusCreateUnfinished/other_record TestStatusCreateUnfinished/extra_job \
    TestStatusCreateUnfinished/unclean_exit TestStatusCreateUnfinished/unwritten_disk TestStatusCreateUnfinished/replaced_disk \
    TestStatusCreateReservation TestStatusCreateReservation/setup TestStatusCreateReservation/boot \
    TestStatusCreateReservation/late_wait TestStatusCreateReservation/late_close TestStatusCreateReservation/clean_close \
    TestStatusCreateHelper TestStatusCreateHelper/refusals TestStatusCreateHelper/interrupted \
    TestStatusCreateHelper/blocked_output TestStatusCreateHelper/closed_output \
    TestStatusCreateHelper/passed TestStatusCreateHelper/failed \
    TestStatusCreateHelper/passed/read TestStatusCreateHelper/passed/read_refusals \
    TestStatusCreateHelper/passed/read_interrupted TestStatusCreateHelper/failed/read \
    TestStatusCreateHelper/passed/serve_refusals TestStatusCreateHelper/passed/serve_closed_output TestStatusCreateHelper/passed/serve_blocked_output \
    TestStatusCreateHelper/passed/serve_owner TestStatusCreateHelper/passed/serve_owner/no_pipe TestStatusCreateHelper/passed/serve_owner/input \
    TestStatusCreateHelper/passed/serve_owner/waiting TestStatusCreateHelper/passed/serve_owner/data TestStatusCreateHelper/passed/serve_owner/standalone \
    TestStatusCreateHelper/passed/serve_owned_completion TestStatusCreateHelper/passed/serve_owned_visits TestStatusCreateHelper/passed/serve_owned_wait TestStatusCreateHelper/passed/serve_owner_lost_in_a_visit \
    TestStatusCreateHelper/passed/serve_takeover TestStatusCreateHelper/passed/serve_blocked_completion \
    TestStatusReadRoute TestStatusRead TestStatusRead/changed_copy TestStatusRead/unchanged_copy \
    TestStatusReadRefusals TestStatusReadUnfinished TestStatusReadFailures \
    TestStatusReadFailures/cancel TestStatusReadFailures/suspend TestStatusReadFailures/changed_checkout \
    TestStatusReadFailures/replaced_source TestStatusReadFailures/lost_reply TestStatusReadFailures/other_record \
    TestStatusReadFailures/extra_job TestStatusReadFailures/unclean_exit TestStatusReadFailures/replaced_copy \
    TestStatusDemand TestStatusDemandVisits TestStatusDemandRequests TestStatusDemandAdmission TestStatusDemandBusy TestStatusDemandRefusals \
    TestStatusDemandPublication TestStatusDemandPublication/short TestStatusDemandPublication/failed TestStatusDemandPublication/late_error TestStatusDemandTakeover \
    TestStatusDemandFailures TestStatusDemandFailures/deadline TestStatusDemandFailures/cancel_boot TestStatusDemandFailures/lost_port \
    TestStatusDemandFailures/replaced_source TestStatusDemandFailures/changed_between_visits TestStatusDemandFailures/changed_during_boot \
    TestStatusDemandFailures/suspend TestStatusDemandFailures/other_record TestStatusDemandFailures/lost_reply \
    TestStatusDemandReserved TestStatusDemandReserved/disk TestStatusDemandReserved/journal TestStatusDemandCanceled TestStatusDemandCanceled/canceled \
    TestStatusDemandCanceled/expired TestStatusDemandCanceled/failed TestStatusDemandCanceled/written \
    TestStatusDemandWait TestStatusDemandWaitLimit TestStatusDemandWaitRefusals TestStatusDemandWaitRefusals/deadline TestStatusDemandWaitRefusals/expired_before_a_bind TestStatusDemandWaitRefusals/expired_after_a_check \
    TestStatusDemandWaitRefusals/expired_after_a_bind TestStatusDemandWaitRefusals/end_of_the_session TestStatusDemandWaitRefusals/canceled TestStatusDemandWaitRefusals/changed_checkout \
    TestStatusDemandWaitRefusals/changed_after_a_bind TestStatusDemandWaitRefusals/replaced_disk TestStatusDemandWaitRefusals/other_error TestStatusDemandWaitRefusals/listener TestStatusDemandWaitRefusals/late_listener \
    TestStatusDemandReplyDeadline TestStatusDemandReplyDeadline/owner TestStatusDemandReplyDeadline/connection \
    TestStatusDemandBlockedReply TestStatusDemandBlockedReply/verified TestStatusDemandBlockedReply/failed \
    TestStatusDemandFailures/replaced_before_launch TestStatusDemandFailures/replaced_journal TestStatusDemandFailures/replaced_during_boot \
    TestStatusDemandFailures/unclean_exit TestStatusDemandFailures/lost_client TestStatusDemandVM \
    $WARM_CASES $PAIR_CASES $JOB_VM_CASES $JOB_EXCHANGE_CASES; do
  if OMIT="$name" STACKFORK_VM_INPUTS=. STACKFORK_VM_MKE2FS=/unused sh .harness/check.sh --engine-vm >out 2>&1; then
    echo "Accepted missing $name" >&2
    exit 1
  fi
  grep -q "Missing passing test $name" out
done
# The other modes must not start the Docker client against a guest.
[ ! -e guestjob ] || { echo "Another mode ran the Docker guest job" >&2; exit 1; }
STACKFORK_VM_INPUTS=. STACKFORK_VM_MKE2FS=/unused sh .harness/check.sh --engine-checkout >out
printf '%s\n' job command built hello >expected
diff -u expected guestjob || { echo "The checkout check must run each Docker guest job group once" >&2; exit 1; }
for mode in job-skip job-subtest-skip job-fail command-skip command-subtest-skip command-fail built-skip built-subtest-skip built-fail hello-skip hello-subtest-skip hello-fail; do
  if CASE="$mode" STACKFORK_VM_INPUTS=. STACKFORK_VM_MKE2FS=/unused sh .harness/check.sh --engine-checkout >out 2>&1; then
    echo "Accepted $mode" >&2
    exit 1
  fi
done
for name in $JOB_CLI_CASES $JOB_COMMAND_CASES $JOB_BUILT_CASES $HELLO_BUILT_CASES; do
  if OMIT="$name" STACKFORK_VM_INPUTS=. STACKFORK_VM_MKE2FS=/unused sh .harness/check.sh --engine-checkout >out 2>&1; then
    echo "Accepted missing $name" >&2
    exit 1
  fi
  # Match the whole line. The parent name is a prefix of its cases.
  grep -Fqx "Missing passing test $name" out
done
rm guestjob
for name in TestDormantView TestPairDiskAdmission TestReadSession TestReadRenewal; do
  if OMIT="$name" STACKFORK_VM_INPUTS=. STACKFORK_VM_MKE2FS=/unused sh .harness/check.sh --engine-checkout >out 2>&1; then
    echo "Accepted missing $name" >&2
    exit 1
  fi
  grep -q "Missing passing test $name" out
done
for sub in main stable stable/recovery probe cycle cycle/before-arm cycle/resume cycle/stop cycle/changed cycle/handoff cycle/handoff-recover cycle/read-admission cycle/handoff-reads cycle/handoff-reads-session cycle/handoff-reads-session-recover cycle/handoff-reads-renew cycle/handoff-reads-renew-stop cycle/handoff-reads-renew-changed cycle/handoff-reads-recover cycle/handoff-reads-stop cycle/loss cycle/loss-stop cycle/phases cycle/repeat cycle/repeat-warm-stop cycle/repeat-stop cycle/repeat-changed cycle/repeat-idle cycle/repeat-active cycle/repeat-idle-stop cycle/repeat-recover cycle/repeat-cancel cycle/repeat-manual cycle/repeat-failed-stop cycle/receipt cycle/checkpoint cycle/handoff-reads-checkpoint cycle/handoff-reads-cancel cycle/warm-admission topic interrupted-write shared-wake interrupted-wake stopped-retry in-place-retry paired paired-volumes; do
  if OMIT="$sub" STACKFORK_VM_INPUTS=. STACKFORK_VM_MKE2FS=/unused sh .harness/check.sh --engine-checkout >out 2>&1; then
    echo "Accepted missing $sub" >&2
    exit 1
  fi
  grep -q "Missing passing test TestPreparedCheckouts/$sub" out
done
sh .harness/check.sh --live >out
printf '%s\n' TestLiveDashboardProxyIntegration TestLiveIdleWake TestLiveHostIdleWake >expected
diff -u expected live
rm bin/docker-compose
if PATH="$scratch/bin" sh .harness/check.sh --engine-cli >out 2>&1; then exit 1; fi
grep -q 'Install docker-compose' out

# The standalone trials must pass with no Docker client on PATH. No mode
# above may run them.
rm bin/docker live
ln -s "$(command -v grep)" bin/grep
[ ! -e standalone ] || { echo "Another mode ran the standalone trials" >&2; exit 1; }
# Later arguments override the settings here. The check must drop STACKFORK_LIVE.
standalone() {
  env PATH="$scratch/bin" STACKFORK_LIVE=1 STACKFORK_VM_INPUTS=. STACKFORK_VM_MKE2FS=/unused "$@" \
    sh .harness/check.sh --engine-standalone >out 2>&1
}
refuse_standalone() {
  message=$1
  shift
  if standalone "$@"; then
    echo "Accepted standalone trials with $*" >&2
    exit 1
  fi
  grep -q "$message" out || { echo "Unexpected result for $*" >&2; cat out >&2; exit 1; }
}
refuse_standalone 'need an Apple silicon Mac' CASE=other-os
refuse_standalone 'need an Apple silicon Mac' CASE=other-arch
refuse_standalone STACKFORK_VM_INPUTS STACKFORK_VM_INPUTS=
refuse_standalone STACKFORK_VM_MKE2FS STACKFORK_VM_MKE2FS=
rm bin/actionlint
refuse_standalone 'Install actionlint' CASE=preflight
printf '#!/bin/sh\nexit 0\n' >bin/actionlint
chmod +x bin/actionlint
[ ! -e standalone ] || { echo "Ran the standalone trials before a refusal" >&2; exit 1; }
standalone CASE=pass || { cat out >&2; exit 1; }
printf '%s\n' run serve warm save verify >expected
diff -u expected standalone
refuse_standalone 'An integration test was skipped' CASE=skip
refuse_standalone 'An integration test was skipped' CASE=subtest-skip
refuse_standalone 'FAIL fixture' CASE=fail
refuse_standalone 'An integration test was skipped' CASE=serve-skip
refuse_standalone 'An integration test was skipped' CASE=serve-subtest-skip
refuse_standalone 'FAIL serve fixture' CASE=serve-fail
refuse_standalone 'An integration test was skipped' CASE=warm-skip
refuse_standalone 'An integration test was skipped' CASE=warm-subtest-skip
refuse_standalone 'FAIL warm fixture' CASE=warm-fail
refuse_standalone 'An integration test was skipped' CASE=save-skip
refuse_standalone 'An integration test was skipped' CASE=save-subtest-skip
refuse_standalone 'FAIL save fixture' CASE=save-fail
refuse_standalone 'An integration test was skipped' CASE=verify-skip
refuse_standalone 'An integration test was skipped' CASE=verify-subtest-skip
refuse_standalone 'FAIL verify fixture' CASE=verify-fail
for name in TestStandaloneBuildIsolation TestStandaloneStatusCLI TestStandaloneIdleCleanup TestStandaloneIdleCLI TestStandaloneIdleReadURLCLI TestStandaloneCheckpointCLI TestStandaloneRecoveryCLI TestStandaloneRecoveryReadURLCLI TestStandalonePairOutput TestStandalonePairOutput/empty TestStandalonePairOutput/short TestStandalonePairOutput/deadline TestStandalonePairOutput/closed TestStandalonePairOutput/complete TestStandalonePairCLI TestStandalonePairIdleCLI TestStandalonePairReopenCLI TestStandalonePairReopenCLI/plain TestStandalonePairReopenCLI/idle \
  TestStandalonePairServeCLI TestStandalonePairServeCLI/plain TestStandalonePairServeCLI/idle \
  TestStandalonePairWarmCLI TestStandalonePairWarmCLI/plain TestStandalonePairWarmCLI/idle \
  TestStandalonePairSaveCLI TestStandalonePairSaveCLI/finished TestStandalonePairSaveCLI/unfinished \
  TestStandalonePairVerifyCLI TestStandalonePairVerifyCLI/saved TestStandalonePairVerifyCLI/idle; do
  refuse_standalone "Missing passing test $name" OMIT="$name"
done
[ ! -e live ] || { echo "The standalone check ran a live test" >&2; exit 1; }
[ ! -e guestjob ] || { echo "Another mode ran the Docker guest job" >&2; exit 1; }

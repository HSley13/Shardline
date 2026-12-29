# Test cases and results

Generated from `go test -race -count=1 ./...` on 2026-12-29 (commit `5c7e43b`, go version go1.27.3 darwin/arm64, Darwin arm64).

**Result: 93 of 93 test cases passed**, with Go's race detector enabled.

The same suite runs in continuous integration on Linux, macOS and Windows for every push (https://github.com/HSley13/Shardline/actions). CI also starts a real cluster with the launch scripts (`shardline.sh` and `shardline.ps1`, including Windows PowerShell 5.1) and checks that jobs complete and that `stop` leaves no process behind. Measured system-level results from the Raspberry Pi deployment are in `results/final/`.

Run it yourself with `make test`.

| Package | What it covers | Tests | Result |
|---|---|---|---|
| `internal/assembler` | first-result-wins assembly of job results | 4 | 4/4 passed |
| `internal/auth` | accounts: registration rules, consent, sign-in, throttling, storage, deletion | 5 | 5/5 passed |
| `internal/config` | flags, environment fallbacks, validation | 6 | 6/6 passed |
| `internal/dashboard` | web API: sign-in protection, cookies, stream, actions (including the stealing switch), downloads, digits and classify | 9 | 9/9 passed |
| `internal/detector` | alive / suspected / dead state machine | 3 | 3/3 passed |
| `internal/eventlog` | CSV event log, history, fresh-run restarts | 5 | 5/5 passed |
| `internal/kernel` | the trained model: accuracy, cross-architecture determinism, single-image classification | 7 | 7/7 passed |
| `internal/launcher` | shardline local log handling | 1 | 1/1 passed |
| `internal/metrics` | sliding throughput window | 2 | 2/2 passed |
| `internal/monitor` | drift detection, hysteresis, cooldown, floor | 9 | 9/9 passed |
| `internal/scheduler` | proportional split into ranges | 7 | 7/7 passed |
| `internal/showcase` | scripted scenarios, their measurements, worker ranking, stealing per phase | 7 | 7/7 passed |
| `internal/worker` | crash-restart delay; slow, fast and heal controls; steal requests and cut ranges | 7 | 7/7 passed |
| `internal/coordinator` | integration: real gRPC cluster — jobs, crashes, hangs, adaptivity, standby, fresh runs, command log, classify on every worker, measured speeds, work stealing, secrets | 21 | 21/21 passed |


## `internal/assembler`

first-result-wins assembly of job results

| Test case | Result | Time |
|---|---|---|
| `TestAssembleInAnyOrder` | ✅ pass | 0.00 s |
| `TestFirstResultWins` | ✅ pass | 0.00 s |
| `TestOverlappingReassignment` | ✅ pass | 0.00 s |
| `TestOutOfRangeRejected` | ✅ pass | 0.00 s |

## `internal/auth`

accounts: registration rules, consent, sign-in, throttling, storage, deletion

| Test case | Result | Time |
|---|---|---|
| `TestRegisterLoginLogout` | ✅ pass | 0.02 s |
| `TestRegistrationRules` | ✅ pass | 0.02 s |
| `TestWrongPasswordsAreThrottled` | ✅ pass | 0.03 s |
| `TestFileStoresOnlyHashesAndSurvivesRestart` | ✅ pass | 0.01 s |
| `TestDeleteAccount` | ✅ pass | 0.01 s |

## `internal/config`

flags, environment fallbacks, validation

| Test case | Result | Time |
|---|---|---|
| `TestCoordinatorDefaults` | ✅ pass | 0.00 s |
| `TestEnvironmentFallback` | ✅ pass | 0.00 s |
| `TestFlagWinsOverEnvironment` | ✅ pass | 0.00 s |
| `TestWorkerSpeedAuto` | ✅ pass | 0.00 s |
| `TestInvalidValuesRejected` | ✅ pass | 0.00 s |
| `TestParseLocal` | ✅ pass | 0.00 s |

## `internal/dashboard`

web API: sign-in protection, cookies, stream, actions, downloads, digits and classify

| Test case | Result | Time |
|---|---|---|
| `TestPublicAndProtectedRoutes` | ✅ pass | 0.01 s |
| `TestAccountLifecycle` | ✅ pass | 0.02 s |
| `TestInviteCode` | ✅ pass | 0.01 s |
| `TestSessionCookieFlags` | ✅ pass | 0.01 s |
| `TestEventStreamSendsSnapshots` | ✅ pass | 0.56 s |
| `TestControl` | ✅ pass | 0.01 s |
| `TestModeResetLifecycle` | ✅ pass | 0.01 s |
| `TestDownloadsOnlyServeKnownFiles` | ✅ pass | 0.01 s |
| `TestDigitsAndClassify` | ✅ pass | 0.02 s |

## `internal/detector`

alive / suspected / dead state machine

| Test case | Result | Time |
|---|---|---|
| `TestHangThresholds` | ✅ pass | 0.00 s |
| `TestHeartbeatRecoversSuspectedWorker` | ✅ pass | 0.00 s |
| `TestCrashIsSuspectedAtOnceThenDead` | ✅ pass | 0.00 s |

## `internal/eventlog`

CSV event log, history, fresh-run restarts

| Test case | Result | Time |
|---|---|---|
| `TestRecorderWritesFiles` | ✅ pass | 0.00 s |
| `TestRecentKeepsLatest` | ✅ pass | 0.00 s |
| `TestWritesAfterCloseAreIgnored` | ✅ pass | 0.00 s |
| `TestSampleTakesMedianLatencyOfJobsSinceLastSample` | ✅ pass | 0.00 s |
| `TestRestartBeginsAFreshRecording` | ✅ pass | 0.00 s |

## `internal/kernel`

the trained model: accuracy, cross-architecture determinism, single-image classification

| Test case | Result | Time |
|---|---|---|
| `TestGoldenPredictions` | ✅ pass | 0.07 s |
| `TestModelAccuracyOnHeldOutImages` | ✅ pass | 2.49 s |
| `TestEmulatedSpeedDoesNotChangeResults` | ✅ pass | 0.73 s |
| `TestSubrangesMatchWholeRange` | ✅ pass | 0.08 s |
| `TestItemsWalkThroughTheImages` | ✅ pass | 0.00 s |
| `TestExtraWorkScalesWithFactor` | ✅ pass | 0.03 s |
| `TestClassifyMatchesRunAndScores` | ✅ pass | 1.06 s |

## `internal/launcher`

shardline local log handling

| Test case | Result | Time |
|---|---|---|
| `TestPrefixWriterEmitsWholeLines` | ✅ pass | 0.00 s |

## `internal/metrics`

sliding throughput window

| Test case | Result | Time |
|---|---|---|
| `TestWindowMeanAndEviction` | ✅ pass | 0.00 s |
| `TestWindowRunningSumStaysAccurate` | ✅ pass | 0.01 s |

## `internal/monitor`

drift detection, hysteresis, cooldown, floor

| Test case | Result | Time |
|---|---|---|
| `TestNoDriftNoReshard` | ✅ pass | 0.00 s |
| `TestRelativeDrift` | ✅ pass | 0.00 s |
| `TestHysteresisRequiresConsecutiveChecks` | ✅ pass | 0.00 s |
| `TestReshardRatiosFollowThroughput` | ✅ pass | 0.00 s |
| `TestCooldown` | ✅ pass | 0.00 s |
| `TestUnmeasuredWorkersAreSkippedAndKeepTheirRatio` | ✅ pass | 0.00 s |
| `TestSingleMeasuredWorkerNeverDrifts` | ✅ pass | 0.00 s |
| `TestResetStreak` | ✅ pass | 0.00 s |
| `TestApplyFloor` | ✅ pass | 0.00 s |

## `internal/scheduler`

proportional split into ranges

| Test case | Result | Time |
|---|---|---|
| `TestSplitProportional` | ✅ pass | 0.00 s |
| `TestSplitLargestRemainder` | ✅ pass | 0.00 s |
| `TestSplitFloor` | ✅ pass | 0.00 s |
| `TestSplitFewerItemsThanWorkers` | ✅ pass | 0.00 s |
| `TestSplitEdgeCases` | ✅ pass | 0.00 s |
| `TestSplitAlwaysSumsToN` | ✅ pass | 0.01 s |
| `TestRanges` | ✅ pass | 0.00 s |

## `internal/showcase`

scripted scenarios, their measurements, worker ranking

| Test case | Result | Time |
|---|---|---|
| `TestEveryScenarioCompletesWithItsMetrics` | ✅ pass | 0.31 s |
| `TestScenarioTargetsByDeclaredSpeed` | ✅ pass | 0.01 s |
| `TestCompareRestoresModeWithReset` | ✅ pass | 0.20 s |
| `TestStartErrors` | ✅ pass | 0.00 s |
| `TestStopCleansUp` | ✅ pass | 0.00 s |
| `TestRankingPrefersMeasuredThroughput` | ✅ pass | 0.00 s |
| `TestStealingIsIsolatedPerScenario` | ✅ pass | 0.25 s |

## `internal/worker`

crash-restart delay; slow, fast and heal controls

| Test case | Result | Time |
|---|---|---|
| `TestStealBeforeTheRangeStarts` | ✅ pass | 0.31 s |
| `TestStealWhileRunningRepliesBeforeTheResult` | ✅ pass | 3.72 s |
| `TestNoStealAfterTheRangeOrWhileFrozen` | ✅ pass | 0.64 s |
| `TestStealSplitsByLivePace` | ✅ pass | 0.00 s |
| `TestCrashRestartDelay` | ✅ pass | 0.30 s |
| `TestNoDelayConfiguredMeansNoMarker` | ✅ pass | 0.00 s |
| `TestSlowFastAndHeal` | ✅ pass | 0.00 s |

## `internal/coordinator`

integration: real gRPC cluster — jobs, crashes, hangs, adaptivity, standby, fresh runs, command log, classify on every worker, measured speeds, secrets

| Test case | Result | Time |
|---|---|---|
| `TestClusterBasic` | ✅ pass | 5.14 s |
| `TestSubmitWithoutWorkersIsUnavailable` | ✅ pass | 0.47 s |
| `TestJobResultMatchesLocalComputation` | ✅ pass | 0.57 s |
| `TestGracefulLeaveAndRejoin` | ✅ pass | 0.50 s |
| `TestJoinTokenEnforced` | ✅ pass | 0.47 s |
| `TestControlRequiresAdminTokenAndKnownWorker` | ✅ pass | 0.47 s |
| `TestCrashMidJobIsReassigned` | ✅ pass | 1.14 s |
| `TestHangIsDetectedByHeartbeatsThenHealed` | ✅ pass | 1.78 s |
| `TestAdaptiveReshardOnSlowdownAndRecovery` | ✅ pass | 3.05 s |
| `TestStaticModeNeverReshardsOnDrift` | ✅ pass | 2.46 s |
| `TestCrashActionReachesWorker` | ✅ pass | 0.48 s |
| `TestSetAdaptiveAndReset` | ✅ pass | 1.82 s |
| `TestStandbyAndFreshStart` | ✅ pass | 1.19 s |
| `TestIdleStandby` | ✅ pass | 1.28 s |
| `TestConfigFileHasNoSecrets` | ✅ pass | 0.49 s |
| `TestJobCutOffByFreshStartIsNotRecorded` | ✅ pass | 0.61 s |
| `TestControlCommandsAreLogged` | ✅ pass | 0.48 s |
| `TestClassifyAsksEveryWorker` | ✅ pass | 3.49 s |
| `TestLastJobDigits` | ✅ pass | 1.96 s |
| `TestMeasuredSpeedIsReported` | ✅ pass | 2.49 s |
| `TestWorkStealingAbsorbsASlowdownWithinAJob` | ✅ pass | 12.73 s |

package app.waffle.android.upload

import app.waffle.android.auth.SessionRecord
import app.waffle.android.data.PendingUpload
import app.waffle.core.mobile.Keyring
import java.io.File
import java.util.concurrent.atomic.AtomicInteger
import kotlinx.coroutines.async
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class UploadQueueCoordinatorTest {
    private val sessionA = SessionRecord(
        did = "did:plc:aaaaaaaaaaaaaaaaaaaaaaaa",
        pdsUrl = "https://pds.example",
        issuer = "https://auth.example",
        clientId = "https://waffle.app/client.json",
        scope = "atproto",
        accessToken = "tok-a",
        refreshToken = "ref-a1",
        expiresAtUnix = 2_000_000_000L,
        dpoPNonce = "",
        keyAlias = "waffle.dpop.a",
    )

    private val sessionB = sessionA.copy(
        did = "did:plc:bbbbbbbbbbbbbbbbbbbbbbbb",
        accessToken = "tok-b",
        refreshToken = "ref-b1",
        keyAlias = "waffle.dpop.b",
    )

    private class RetryableErr : Exception("retryable")
    private class ReauthErr : Exception("reauth")
    private class PermanentErr : Exception("permanent 400")
    private class UnauthorizedErr : Exception("spaces: xrpc request failed with status 401 (AuthenticationRequired)")

    private val classifier = object : UploadErrorClassifier {
        override fun isRetryable(e: Exception): Boolean = e is RetryableErr
        override fun isReauthRequired(e: Exception): Boolean = e is ReauthErr
    }

    private class FakeBackend : UploadQueueBackend {
        val jobs = linkedMapOf<String, MutableJob>()
        val completedCalls = mutableListOf<String>()
        var closed = false
        var nextId = 1

        data class MutableJob(
            val id: String,
            val conversationId: String,
            var state: String = "pending",
            var completedSteps: Long = 0L,
            val totalSteps: Long = 2L,
            var lastError: String = "",
        )

        override fun prepareSend(
            conversationId: String,
            stagingDir: String,
            aspectWidth: Long,
            aspectHeight: Long,
        ): String {
            if (prepareFailures > 0) {
                prepareFailures--
                throw prepareFailure ?: UnauthorizedErr()
            }
            val id = "job-${nextId++}"
            jobs[id] = MutableJob(id = id, conversationId = conversationId)
            return id
        }

        override fun uploadRequest(uploadId: String): UploadStepRequest {
            val job = jobs[uploadId] ?: error("unknown job $uploadId")
            return UploadStepRequest(
                method = "POST",
                url = "https://pds.example/xrpc/step/${job.completedSteps}",
                contentType = "application/octet-stream",
                authorization = "DPoP tok",
                dpop = "proof",
                bodyPath = "",
                bodyBytes = ByteArray(4),
                stepIndex = job.completedSteps,
                totalSteps = job.totalSteps,
            )
        }

        val completedStepCalls = mutableListOf<Long>()
        val retriedCalls = mutableListOf<String>()
        var prepareFailures = 0
        var prepareFailure: Exception? = null
        var behavior: ((String, Long, Long, ByteArray, String) -> Boolean)? = null

        override fun completeUploadStep(
            uploadId: String,
            stepIndex: Long,
            status: Long,
            body: ByteArray,
            dpopNonce: String,
        ): Boolean {
            completedCalls += uploadId
            completedStepCalls += stepIndex
            behavior?.let { return it(uploadId, stepIndex, status, body, dpopNonce) }
            val job = jobs[uploadId] ?: error("unknown job $uploadId")
            when (status.toInt()) {
                200 -> {
                    job.completedSteps++
                    if (job.completedSteps >= job.totalSteps) {
                        jobs.remove(uploadId)
                        return true
                    }
                    return false
                }
                401 -> throw ReauthErr()
                503 -> {
                    job.lastError = "HTTP 503"
                    throw RetryableErr()
                }
                else -> {
                    job.state = "failed"
                    job.lastError = "HTTP $status"
                    throw PermanentErr()
                }
            }
        }

        override fun retryUpload(uploadId: String) {
            retriedCalls += uploadId
            val job = jobs[uploadId] ?: error("unknown job $uploadId")
            job.state = "pending"
            job.lastError = ""
            job.completedSteps = 0
        }

        override fun pendingUploads(): List<PendingUpload> = jobs.values.map {
            PendingUpload(
                id = it.id,
                conversationId = it.conversationId,
                state = it.state,
                completedSteps = it.completedSteps,
                totalSteps = it.totalSteps,
                createdAtMs = 1L,
                lastError = it.lastError,
            )
        }

        override fun cancelUpload(uploadId: String) {
            jobs.remove(uploadId)
        }

        override fun attachKeyring(keyring: Keyring?) = Unit

        override fun close() {
            closed = true
        }
    }

    @Test
    fun singleOwnerDrainsJobsEnqueuedMidRunWithoutStaleSnapshots() = runBlocking {
        val backend = FakeBackend()
        val openCount = AtomicInteger(0)
        val publishedCount = AtomicInteger(0)
        val firstStepStarted = CompletableDeferred<Unit>()
        val releaseFirstStep = CompletableDeferred<Unit>()
        var currentSession: SessionRecord? = sessionA

        lateinit var coordinator: UploadQueueCoordinator
        coordinator = UploadQueueCoordinator(
            sessionProvider = { currentSession },
            signOutMatching = { _, _ -> true },
            scheduleAccountWork = { _, _, _ -> },
            cancelAccountWork = { _ -> },
            onPublished = { publishedCount.incrementAndGet() },
            backendFactory = { _, _ ->
                openCount.incrementAndGet()
                backend
            },
            httpExecutor = { req ->
                if (req.stepIndex == 0L && !firstStepStarted.isCompleted) {
                    firstStepStarted.complete(Unit)
                    runBlocking { releaseFirstStep.await() }
                }
                UploadHttpResponse(status = 200, body = ByteArray(0), dpopNonce = "")
            },
            errorClassifier = classifier,
        )

        val job1 = coordinator.prepareSend(sessionA, "conv-1", File("/tmp/s1"), 720, 1280).getOrThrow()
        assertEquals(1, coordinator.pendingUploads.value.size)

        val drain = async { coordinator.drainAccount(sessionA.did, sessionA.keyAlias) }
        firstStepStarted.await()

        // Enqueue a second job while the first job's HTTP step is in flight.
        val job2 = coordinator.prepareSend(sessionA, "conv-2", File("/tmp/s2"), 720, 1280).getOrThrow()
        assertEquals(listOf(job1, job2), coordinator.pendingUploads.value.map { it.id })
        releaseFirstStep.complete(Unit)

        assertEquals(UploadQueueCoordinator.DrainOutcome.Completed, drain.await())
        assertEquals(1, openCount.get())
        assertTrue(coordinator.pendingUploads.value.isEmpty())
        assertEquals(1, publishedCount.get())
    }

    @Test
    fun cancelMidFlightDoesNotResurrectCancelledJob() = runBlocking {
        val backend = FakeBackend()
        val stepStarted = CompletableDeferred<Unit>()
        val releaseStep = CompletableDeferred<Unit>()

        val coordinator = UploadQueueCoordinator(
            sessionProvider = { sessionA },
            signOutMatching = { _, _ -> true },
            scheduleAccountWork = { _, _, _ -> },
            cancelAccountWork = { _ -> },
            onPublished = {},
            backendFactory = { _, _ -> backend },
            httpExecutor = {
                stepStarted.complete(Unit)
                runBlocking { releaseStep.await() }
                UploadHttpResponse(status = 200, body = ByteArray(0), dpopNonce = "")
            },
            errorClassifier = classifier,
        )

        val job1 = coordinator.prepareSend(sessionA, "conv-1", File("/tmp/s1"), 720, 1280).getOrThrow()
        val drain = async { coordinator.drainAccount(sessionA.did, sessionA.keyAlias) }
        stepStarted.await()

        coordinator.cancelUpload(job1)
        assertTrue(coordinator.pendingUploads.value.isEmpty())
        releaseStep.complete(Unit)

        assertEquals(UploadQueueCoordinator.DrainOutcome.Completed, drain.await())
        assertTrue(backend.completedCalls.isEmpty())
        assertTrue(coordinator.pendingUploads.value.isEmpty())
    }

    @Test
    fun logoutMidDrainAbortsBeforeCompletingAndCancelsWork() = runBlocking {
        val backend = FakeBackend()
        val stepStarted = CompletableDeferred<Unit>()
        val releaseStep = CompletableDeferred<Unit>()
        val cancelledAccounts = mutableListOf<String>()
        var currentSession: SessionRecord? = sessionA

        val coordinator = UploadQueueCoordinator(
            sessionProvider = { currentSession },
            signOutMatching = { _, _ -> true },
            scheduleAccountWork = { _, _, _ -> },
            cancelAccountWork = { did -> cancelledAccounts += did },
            onPublished = {},
            backendFactory = { _, _ -> backend },
            httpExecutor = {
                stepStarted.complete(Unit)
                runBlocking { releaseStep.await() }
                UploadHttpResponse(status = 200, body = ByteArray(0), dpopNonce = "")
            },
            errorClassifier = classifier,
        )

        assertTrue(coordinator.prepareSend(sessionA, "conv-1", File("/tmp/s1"), 720, 1280).isSuccess)
        val drain = async { coordinator.drainAccount(sessionA.did, sessionA.keyAlias) }
        stepStarted.await()

        // Switch to account B mid-flight.
        currentSession = sessionB
        coordinator.onSignedOut()
        releaseStep.complete(Unit)

        assertEquals(UploadQueueCoordinator.DrainOutcome.Skipped, drain.await())
        assertTrue(backend.completedCalls.isEmpty())
        assertTrue(backend.closed)
        assertEquals(listOf(sessionA.did), cancelledAccounts)
    }

    @Test
    fun reauthDuringDrainSignsOutMatchingDidAndKeyAlias() = runBlocking {
        val backend = FakeBackend()
        val signedOutPairs = mutableListOf<Pair<String, String>>()

        val coordinator = UploadQueueCoordinator(
            sessionProvider = { sessionA },
            signOutMatching = { did, alias ->
                signedOutPairs += did to alias
                true
            },
            scheduleAccountWork = { _, _, _ -> },
            cancelAccountWork = {},
            onPublished = {},
            backendFactory = { _, _ -> backend },
            httpExecutor = { UploadHttpResponse(status = 401, body = ByteArray(0), dpopNonce = "") },
            errorClassifier = classifier,
        )

        assertTrue(coordinator.prepareSend(sessionA, "conv-1", File("/tmp/s1"), 720, 1280).isSuccess)
        val outcome = coordinator.drainAccount(sessionA.did, sessionA.keyAlias)
        assertEquals(UploadQueueCoordinator.DrainOutcome.ReauthRequired, outcome)
        assertEquals(listOf(sessionA.did to sessionA.keyAlias), signedOutPairs)
        assertTrue(backend.closed)
    }

    @Test
    fun permanentFailureMarksJobFailedAndSkipsWithoutInfiniteRetry() = runBlocking {
        val backend = FakeBackend()
        val coordinator = UploadQueueCoordinator(
            sessionProvider = { sessionA },
            signOutMatching = { _, _ -> true },
            scheduleAccountWork = { _, _, _ -> },
            cancelAccountWork = {},
            onPublished = {},
            backendFactory = { _, _ -> backend },
            httpExecutor = { UploadHttpResponse(status = 400, body = ByteArray(0), dpopNonce = "") },
            errorClassifier = classifier,
        )

        assertTrue(coordinator.prepareSend(sessionA, "conv-1", File("/tmp/s1"), 720, 1280).isSuccess)
        val outcome = coordinator.drainAccount(sessionA.did, sessionA.keyAlias)
        assertEquals(UploadQueueCoordinator.DrainOutcome.Completed, outcome)
        assertEquals(1, coordinator.pendingUploads.value.size)
        assertTrue(coordinator.pendingUploads.value.first().isFailed)
        assertFalse(coordinator.pendingUploads.value.first().lastError.isBlank())
    }

    @Test
    fun permanentBackendOpenFailureSkipsInsteadOfInfiniteRetry() = runBlocking {
        val coordinator = UploadQueueCoordinator(
            sessionProvider = { sessionA },
            signOutMatching = { _, _ -> true },
            scheduleAccountWork = { _, _, _ -> },
            cancelAccountWork = {},
            onPublished = {},
            backendFactory = { _, _ -> throw IllegalStateException("DPoP key missing") },
            httpExecutor = { error("should not execute HTTP") },
            errorClassifier = classifier,
        )

        val outcome = coordinator.drainAccount(sessionA.did, sessionA.keyAlias)
        assertEquals(UploadQueueCoordinator.DrainOutcome.Skipped, outcome)
    }

    @Test
    fun nudgePendingUploadsUsesAppendPolicyInsteadOfReplacingInFlightWorker() = runBlocking {
        val backend = FakeBackend()
        val replaceFlags = mutableListOf<Boolean>()
        val coordinator = UploadQueueCoordinator(
            sessionProvider = { sessionA },
            signOutMatching = { _, _ -> true },
            scheduleAccountWork = { _, _, replace -> replaceFlags += replace },
            cancelAccountWork = {},
            onPublished = {},
            backendFactory = { _, _ -> backend },
            httpExecutor = { UploadHttpResponse(status = 200, body = ByteArray(0), dpopNonce = "") },
            errorClassifier = classifier,
        )

        assertTrue(coordinator.prepareSend(sessionA, "conv-1", File("/tmp/s1"), 720, 1280).isSuccess)
        coordinator.nudgePendingUploads(sessionA)
        assertEquals(listOf(false, false), replaceFlags)
    }

    @Test
    fun staleActivationAbortsAndClosesBackendWhenAccountSwitched() = runBlocking {
        val backend = FakeBackend()
        var active = true
        val coordinator = UploadQueueCoordinator(
            sessionProvider = { sessionA },
            signOutMatching = { _, _ -> true },
            scheduleAccountWork = { _, _, _ -> },
            cancelAccountWork = {},
            onPublished = {},
            backendFactory = { _, _ ->
                // Simulate account switch completing while backend was opening.
                active = false
                backend
            },
            httpExecutor = { error("should not execute HTTP") },
            errorClassifier = classifier,
        )

        coordinator.activateAccount(sessionA, isStillActive = { active })
        assertTrue(backend.closed)
        assertTrue(coordinator.pendingUploads.value.isEmpty())
    }

    @Test
    fun failedUploadRetryInvokesRetryUploadAndCompletesAfterRestart() = runBlocking {
        val backend = FakeBackend()
        var httpStatus = 400
        fun newCoordinator() = UploadQueueCoordinator(
            sessionProvider = { sessionA },
            signOutMatching = { _, _ -> true },
            scheduleAccountWork = { _, _, _ -> },
            cancelAccountWork = {},
            onPublished = {},
            backendFactory = { _, _ -> backend },
            httpExecutor = { UploadHttpResponse(status = httpStatus, body = ByteArray(0), dpopNonce = "") },
            errorClassifier = classifier,
        )
        val first = newCoordinator()
        val jobId = first.prepareSend(sessionA, "conv-1", File("/tmp/s1"), 720, 1280).getOrThrow()
        assertEquals(UploadQueueCoordinator.DrainOutcome.Completed, first.drainAccount(sessionA.did, sessionA.keyAlias))
        assertTrue(first.pendingUploads.value.single().isFailed)

        httpStatus = 200
        // New coordinator simulates process restart over the same persisted queue.
        val restarted = newCoordinator()
        assertTrue(restarted.retryUpload(sessionA, jobId).isSuccess)
        assertEquals(listOf(jobId), backend.retriedCalls)
        assertEquals(UploadQueueCoordinator.DrainOutcome.Completed, restarted.drainAccount(sessionA.did, sessionA.keyAlias))
        assertTrue(restarted.pendingUploads.value.isEmpty())
        assertEquals(listOf(0L, 0L, 1L), backend.completedStepCalls)
    }

    @Test
    fun staleCallerSessionCannotOpenBackendOrScheduleWorkAfterSignOutOrSwitch() = runBlocking {
        var current: SessionRecord? = null
        var opens = 0
        val scheduled = mutableListOf<String>()
        val coordinator = UploadQueueCoordinator(
            sessionProvider = { current },
            signOutMatching = { _, _ -> true },
            scheduleAccountWork = { did, _, _ -> scheduled += did },
            cancelAccountWork = {},
            onPublished = {},
            backendFactory = { _, _ -> opens++; FakeBackend() },
            httpExecutor = { error("should not execute HTTP") },
            errorClassifier = classifier,
        )
        assertTrue(coordinator.prepareSend(sessionA, "conv-1", File("/tmp/s1"), 720, 1280).isFailure)
        assertTrue(coordinator.retryUpload(sessionA, "job-1").isFailure)
        coordinator.nudgePendingUploads(sessionA)
        assertEquals(0, opens)
        assertTrue(scheduled.isEmpty())

        current = sessionB
        assertTrue(coordinator.prepareSend(sessionA, "conv-1", File("/tmp/s1"), 720, 1280).isFailure)
        assertTrue(coordinator.retryUpload(sessionA, "job-1").isFailure)
        coordinator.nudgePendingUploads(sessionA)
        assertEquals(0, opens)
        assertTrue(scheduled.isEmpty())
    }

    @Test
    fun permanentCompleteErrorThatLeavesJobRunnableStopsAfterOneAttempt() = runBlocking {
        val backend = FakeBackend()
        backend.behavior = { _, _, _, _, _ -> throw PermanentErr() }
        val coordinator = UploadQueueCoordinator(
            sessionProvider = { sessionA },
            signOutMatching = { _, _ -> true },
            scheduleAccountWork = { _, _, _ -> },
            cancelAccountWork = {},
            onPublished = {},
            backendFactory = { _, _ -> backend },
            httpExecutor = { UploadHttpResponse(status = 200, body = ByteArray(0), dpopNonce = "") },
            errorClassifier = classifier,
        )
        assertTrue(coordinator.prepareSend(sessionA, "conv-1", File("/tmp/s1"), 720, 1280).isSuccess)
        assertEquals(
            UploadQueueCoordinator.DrainOutcome.Completed,
            coordinator.drainAccount(sessionA.did, sessionA.keyAlias),
        )
        assertEquals(1, backend.completedCalls.size)
    }

    @Test
    fun invalidToken401WithoutDpopNonceRefreshesOnceAndSignsOutWhenNotRotated() = runBlocking {
        val backend = FakeBackend()
        backend.behavior = { _, _, _, _, _ -> throw RetryableErr() }
        val signedOut = mutableListOf<Pair<String, String>>()
        var refreshCalls = 0
        val coordinator = UploadQueueCoordinator(
            sessionProvider = { sessionA },
            signOutMatching = { did, alias -> signedOut += did to alias; true },
            scheduleAccountWork = { _, _, _ -> },
            cancelAccountWork = {},
            onPublished = {},
            backendFactory = { _, _ -> backend },
            httpExecutor = {
                UploadHttpResponse(
                    status = 401,
                    body = """{"error":"invalid_token"}""".encodeToByteArray(),
                    dpopNonce = "",
                )
            },
            errorClassifier = classifier,
            refreshCoordinatorSession = { _, _, _ -> refreshCalls++; false },
        )
        assertTrue(coordinator.prepareSend(sessionA, "conv-1", File("/tmp/s1"), 720, 1280).isSuccess)
        assertEquals(
            UploadQueueCoordinator.DrainOutcome.ReauthRequired,
            coordinator.drainAccount(sessionA.did, sessionA.keyAlias),
        )
        assertEquals(1, refreshCalls)
        assertEquals(1, backend.completedCalls.size)
        assertEquals(listOf(sessionA.did to sessionA.keyAlias), signedOut)
    }

    @Test
    fun invalidToken401AfterSuccessfulRefreshStillReauthsInsteadOfLooping() = runBlocking {
        val backend = FakeBackend()
        backend.behavior = { _, _, _, _, _ -> throw RetryableErr() }
        var refreshCalls = 0
        val coordinator = UploadQueueCoordinator(
            sessionProvider = { sessionA },
            signOutMatching = { _, _ -> true },
            scheduleAccountWork = { _, _, _ -> },
            cancelAccountWork = {},
            onPublished = {},
            backendFactory = { _, _ -> backend },
            httpExecutor = {
                UploadHttpResponse(
                    status = 401,
                    body = """{"error":"invalid_token"}""".encodeToByteArray(),
                    dpopNonce = "",
                )
            },
            errorClassifier = classifier,
            refreshCoordinatorSession = { _, _, _ -> refreshCalls++; true },
        )
        assertTrue(coordinator.prepareSend(sessionA, "conv-1", File("/tmp/s1"), 720, 1280).isSuccess)
        assertEquals(
            UploadQueueCoordinator.DrainOutcome.ReauthRequired,
            coordinator.drainAccount(sessionA.did, sessionA.keyAlias),
        )
        assertEquals(1, refreshCalls)
        assertEquals(2, backend.completedCalls.size)
    }

    @Test
    fun dpopNonce401RetriesAreBounded() = runBlocking {
        val backend = FakeBackend()
        backend.behavior = { _, _, _, _, _ -> throw RetryableErr() }
        val coordinator = UploadQueueCoordinator(
            sessionProvider = { sessionA },
            signOutMatching = { _, _ -> true },
            scheduleAccountWork = { _, _, _ -> },
            cancelAccountWork = {},
            onPublished = {},
            backendFactory = { _, _ -> backend },
            httpExecutor = {
                UploadHttpResponse(
                    status = 401,
                    body = """{"error":"use_dpop_nonce"}""".encodeToByteArray(),
                    dpopNonce = "next-nonce",
                )
            },
            errorClassifier = classifier,
        )
        assertTrue(coordinator.prepareSend(sessionA, "conv-1", File("/tmp/s1"), 720, 1280).isSuccess)
        assertEquals(
            UploadQueueCoordinator.DrainOutcome.Retry,
            coordinator.drainAccount(sessionA.did, sessionA.keyAlias),
        )
        assertEquals(3, backend.completedCalls.size)
    }

    @Test
    fun completeUploadStepUsesPersistedInFlightStepMetadata() = runBlocking {
        val backend = FakeBackend()
        val store = RecordingInFlightStepStore()
        val observed = mutableListOf<InFlightStepRecord?>()
        val coordinator = UploadQueueCoordinator(
            sessionProvider = { sessionA },
            signOutMatching = { _, _ -> true },
            scheduleAccountWork = { _, _, _ -> },
            cancelAccountWork = {},
            onPublished = {},
            backendFactory = { _, _ -> backend },
            httpExecutor = { req ->
                val record = store.load(sessionA.did)
                observed += record
                assertEquals(req.stepIndex, record?.stepIndex)
                UploadHttpResponse(status = 200, body = ByteArray(0), dpopNonce = "")
            },
            errorClassifier = classifier,
            inFlightStore = store,
        )
        assertTrue(coordinator.prepareSend(sessionA, "conv-1", File("/tmp/s1"), 720, 1280).isSuccess)
        assertEquals(
            UploadQueueCoordinator.DrainOutcome.Completed,
            coordinator.drainAccount(sessionA.did, sessionA.keyAlias),
        )
        assertEquals(listOf(0L, 1L), backend.completedStepCalls)
        assertEquals(listOf(0L, 1L), observed.map { it?.stepIndex })
        assertNull(store.load(sessionA.did))
    }

    @Test
    fun fileInFlightStepStoreIsAccountScopedAndPersists() {
        val root = File.createTempFile("sippy-inflight-", "").let { f ->
            f.delete()
            f.mkdirs()
            f
        }
        try {
            val store = FileInFlightStepStore(root)
            store.save(sessionA.did, InFlightStepRecord("job-a", 3))
            store.save(sessionB.did, InFlightStepRecord("job-b", 7))
            assertEquals(InFlightStepRecord("job-a", 3), store.load(sessionA.did))
            assertEquals(InFlightStepRecord("job-b", 7), store.load(sessionB.did))
            store.clear(sessionA.did)
            assertNull(store.load(sessionA.did))
            assertEquals(InFlightStepRecord("job-b", 7), store.load(sessionB.did))
        } finally {
            root.deleteRecursively()
        }
    }

    private class RecordingInFlightStepStore : InFlightStepStore {
        private val records = mutableMapOf<String, InFlightStepRecord>()
        override fun save(did: String, record: InFlightStepRecord) {
            records[did] = record
        }
        override fun load(did: String): InFlightStepRecord? = records[did]
        override fun clear(did: String) {
            records.remove(did)
        }
    }

    @Test
    fun accountSwitchBetweenSessionCheckAndLockAbortsPrepareNudgeAndDrain() = runBlocking {
        var invocations = 0
        val coordinator = UploadQueueCoordinator(
            sessionProvider = {
                invocations++
                if (invocations == 2) sessionB else sessionA
            },
            signOutMatching = { _, _ -> error("must not sign out") },
            scheduleAccountWork = { _, _, _ -> error("must not schedule") },
            cancelAccountWork = {},
            onPublished = {},
            backendFactory = { _, _ -> error("must not open backend") },
            httpExecutor = { error("must not execute HTTP") },
            errorClassifier = classifier,
        )
        assertTrue(coordinator.prepareSend(sessionA, "conv-1", File("/tmp/s1"), 720, 1280).isFailure)
        invocations = 0
        coordinator.nudgePendingUploads(sessionA)
        invocations = 0
        assertEquals(
            UploadQueueCoordinator.DrainOutcome.Skipped,
            coordinator.drainAccount(sessionA.did, sessionA.keyAlias),
        )
    }

    @Test
    fun staleCallerCannotTearDownAnotherAccountsActiveBackend() = runBlocking {
        val backendB = FakeBackend()
        var current: SessionRecord? = sessionB
        var opens = 0
        val scheduled = mutableListOf<String>()
        val coordinator = UploadQueueCoordinator(
            sessionProvider = { current },
            signOutMatching = { _, _ -> true },
            scheduleAccountWork = { did, _, _ -> scheduled += did },
            cancelAccountWork = {},
            onPublished = {},
            backendFactory = { _, _ -> opens++; backendB },
            httpExecutor = { error("must not execute HTTP") },
            errorClassifier = classifier,
        )
        coordinator.activateAccount(sessionB)
        assertEquals(1, opens)
        assertFalse(backendB.closed)

        current = null
        assertTrue(coordinator.prepareSend(sessionA, "conv-1", File("/tmp/s1"), 720, 1280).isFailure)
        assertTrue(coordinator.retryUpload(sessionA, "job-1").isFailure)
        coordinator.nudgePendingUploads(sessionA)
        assertEquals(1, opens)
        assertFalse(backendB.closed)
        assertTrue(scheduled.isEmpty())
    }

    @Test
    fun invalidToken401WithDpopNonceHeaderStillRefreshesAndReauths() = runBlocking {
        val backend = FakeBackend()
        backend.behavior = { _, _, _, _, _ -> throw RetryableErr() }
        val signedOut = mutableListOf<Pair<String, String>>()
        var refreshCalls = 0
        val coordinator = UploadQueueCoordinator(
            sessionProvider = { sessionA },
            signOutMatching = { did, alias -> signedOut += did to alias; true },
            scheduleAccountWork = { _, _, _ -> },
            cancelAccountWork = {},
            onPublished = {},
            backendFactory = { _, _ -> backend },
            httpExecutor = {
                UploadHttpResponse(
                    status = 401,
                    body = """{"error":"invalid_token","message":"revoked"}""".encodeToByteArray(),
                    dpopNonce = "fresh-nonce",
                )
            },
            errorClassifier = classifier,
            refreshCoordinatorSession = { _, _, _ -> refreshCalls++; false },
        )
        assertTrue(coordinator.prepareSend(sessionA, "conv-1", File("/tmp/s1"), 720, 1280).isSuccess)
        assertEquals(
            UploadQueueCoordinator.DrainOutcome.ReauthRequired,
            coordinator.drainAccount(sessionA.did, sessionA.keyAlias),
        )
        assertEquals(1, refreshCalls)
        assertEquals(1, backend.completedCalls.size)
        assertEquals(listOf(sessionA.did to sessionA.keyAlias), signedOut)
    }

    @Test
    fun nonceHeader401WithAuthenticationRequiredStillRefreshesAndReauths() = runBlocking {
        val backend = FakeBackend()
        backend.behavior = { _, _, _, _, _ -> throw RetryableErr() }
        val signedOut = mutableListOf<Pair<String, String>>()
        var refreshCalls = 0
        val coordinator = UploadQueueCoordinator(
            sessionProvider = { sessionA },
            signOutMatching = { did, alias -> signedOut += did to alias; true },
            scheduleAccountWork = { _, _, _ -> },
            cancelAccountWork = {},
            onPublished = {},
            backendFactory = { _, _ -> backend },
            httpExecutor = {
                UploadHttpResponse(
                    status = 401,
                    body = """{"error":"AuthenticationRequired"}""".encodeToByteArray(),
                    dpopNonce = "fresh-nonce",
                )
            },
            errorClassifier = classifier,
            refreshCoordinatorSession = { _, _, _ -> refreshCalls++; false },
        )
        assertTrue(coordinator.prepareSend(sessionA, "conv-1", File("/tmp/s1"), 720, 1280).isSuccess)
        assertEquals(
            UploadQueueCoordinator.DrainOutcome.ReauthRequired,
            coordinator.drainAccount(sessionA.did, sessionA.keyAlias),
        )
        assertEquals(1, refreshCalls)
        assertEquals(1, backend.completedCalls.size)
        assertEquals(listOf(sessionA.did to sessionA.keyAlias), signedOut)
    }

    @Test
    fun prepareSendRefreshesRejectedTokenOnceAndRetries() = runBlocking {
        val backend = FakeBackend().apply {
            prepareFailures = 1
            prepareFailure = UnauthorizedErr()
        }
        var refreshCalls = 0
        val rejectedTokens = mutableListOf<String?>()
        val coordinator = UploadQueueCoordinator(
            sessionProvider = { sessionA },
            signOutMatching = { _, _ -> true },
            scheduleAccountWork = { _, _, _ -> },
            cancelAccountWork = {},
            onPublished = {},
            backendFactory = { _, _ -> backend },
            refreshCoordinatorSession = { _, _, token ->
                refreshCalls++
                rejectedTokens += token
                true
            },
            errorClassifier = classifier,
        )
        val result = coordinator.prepareSend(sessionA, "conv-1", File("/tmp/s1"), 720, 1280)
        assertTrue(result.isSuccess)
        assertEquals(1, refreshCalls)
        assertEquals(listOf(sessionA.accessToken), rejectedTokens)
        assertEquals(1, coordinator.pendingUploads.value.size)
    }
}

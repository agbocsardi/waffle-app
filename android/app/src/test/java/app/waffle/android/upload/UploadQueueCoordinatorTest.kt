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

        override fun completeUpload(
            uploadId: String,
            status: Long,
            body: ByteArray,
            dpopNonce: String,
        ): Boolean {
            completedCalls += uploadId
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
            persistRotation = { _, _, _ -> null },
            signOutMatching = { _, _ -> true },
            scheduleAccountWork = { _, _, _ -> },
            cancelAccountWork = { _ -> },
            onPublished = { publishedCount.incrementAndGet() },
            backendFactory = { _, _, _ ->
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
            persistRotation = { _, _, _ -> null },
            signOutMatching = { _, _ -> true },
            scheduleAccountWork = { _, _, _ -> },
            cancelAccountWork = { _ -> },
            onPublished = {},
            backendFactory = { _, _, _ -> backend },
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
            persistRotation = { _, _, _ -> null },
            signOutMatching = { _, _ -> true },
            scheduleAccountWork = { _, _, _ -> },
            cancelAccountWork = { did -> cancelledAccounts += did },
            onPublished = {},
            backendFactory = { _, _, _ -> backend },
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
            persistRotation = { _, _, _ -> null },
            signOutMatching = { did, alias ->
                signedOutPairs += did to alias
                true
            },
            scheduleAccountWork = { _, _, _ -> },
            cancelAccountWork = {},
            onPublished = {},
            backendFactory = { _, _, _ -> backend },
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
            persistRotation = { _, _, _ -> null },
            signOutMatching = { _, _ -> true },
            scheduleAccountWork = { _, _, _ -> },
            cancelAccountWork = {},
            onPublished = {},
            backendFactory = { _, _, _ -> backend },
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
            persistRotation = { _, _, _ -> null },
            signOutMatching = { _, _ -> true },
            scheduleAccountWork = { _, _, _ -> },
            cancelAccountWork = {},
            onPublished = {},
            backendFactory = { _, _, _ -> throw IllegalStateException("DPoP key missing") },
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
            persistRotation = { _, _, _ -> null },
            signOutMatching = { _, _ -> true },
            scheduleAccountWork = { _, _, replace -> replaceFlags += replace },
            cancelAccountWork = {},
            onPublished = {},
            backendFactory = { _, _, _ -> backend },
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
            persistRotation = { _, _, _ -> null },
            signOutMatching = { _, _ -> true },
            scheduleAccountWork = { _, _, _ -> },
            cancelAccountWork = {},
            onPublished = {},
            backendFactory = { _, _, _ ->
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
}

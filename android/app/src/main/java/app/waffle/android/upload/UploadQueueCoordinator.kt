package app.waffle.android.upload

import android.content.Context
import android.util.Log
import app.waffle.android.WaffleApplication
import app.waffle.android.auth.AuthRepository
import app.waffle.android.auth.KeyringStore
import app.waffle.android.auth.KeystoreSigner
import app.waffle.android.auth.SessionRecord
import app.waffle.android.data.AccountScope
import app.waffle.android.data.PendingUpload
import app.waffle.core.mobile.Keyring
import app.waffle.core.mobile.Listener
import app.waffle.core.mobile.Mobile
import app.waffle.core.mobile.Session as CoreSession
import app.waffle.core.mobile.UploadManager
import java.io.File
import java.io.FileInputStream
import java.net.HttpURLConnection
import java.net.URL
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext

// Thin seams over core UploadManager and HTTP execution so UploadQueueCoordinator
// can be thoroughly unit-tested on JVM without mocking gomobile JNI.
internal data class UploadStepRequest(
    val method: String,
    val url: String,
    val contentType: String,
    val authorization: String,
    val dpop: String,
    val bodyPath: String,
    val bodyBytes: ByteArray,
    val stepIndex: Long,
    val totalSteps: Long,
)

internal data class UploadHttpResponse(
    val status: Int,
    val body: ByteArray,
    val dpopNonce: String,
)

internal interface UploadQueueBackend {
    fun prepareSend(
        conversationId: String,
        stagingDir: String,
        aspectWidth: Long,
        aspectHeight: Long,
    ): String

    fun uploadRequest(uploadId: String): UploadStepRequest

    fun completeUpload(
        uploadId: String,
        status: Long,
        body: ByteArray,
        dpopNonce: String,
    ): Boolean

    fun pendingUploads(): List<PendingUpload>

    fun cancelUpload(uploadId: String)

    fun attachKeyring(keyring: Keyring?)

    fun close()
}

internal fun interface UploadBackendFactory {
    fun open(
        session: SessionRecord,
        onSessionChanged: (CoreSession) -> Unit,
        onDataChanged: (String) -> Unit,
    ): UploadQueueBackend
}

internal fun interface UploadHttpExecutor {
    fun execute(request: UploadStepRequest): UploadHttpResponse
}

internal interface UploadErrorClassifier {
    fun isRetryable(e: Exception): Boolean
    fun isReauthRequired(e: Exception): Boolean
}

internal object CoreUploadErrorClassifier : UploadErrorClassifier {
    override fun isRetryable(e: Exception): Boolean = Mobile.isUploadRetryable(e)
    override fun isReauthRequired(e: Exception): Boolean = Mobile.isReauthRequired(e)
}

internal object DefaultUploadHttpExecutor : UploadHttpExecutor {
    override fun execute(request: UploadStepRequest): UploadHttpResponse {
        val conn = (URL(request.url).openConnection() as HttpURLConnection)
        return try {
            conn.requestMethod = request.method.ifBlank { "POST" }
            conn.doOutput = true
            conn.connectTimeout = 30_000
            conn.readTimeout = 60_000
            conn.setRequestProperty("Content-Type", request.contentType)
            conn.setRequestProperty("Authorization", request.authorization)
            conn.setRequestProperty("DPoP", request.dpop)

            if (request.bodyPath.isNotBlank()) {
                val file = File(request.bodyPath)
                conn.setFixedLengthStreamingMode(file.length())
                FileInputStream(file).use { input ->
                    conn.outputStream.use { output -> input.copyTo(output) }
                }
            } else {
                conn.setFixedLengthStreamingMode(request.bodyBytes.size.toLong())
                conn.outputStream.use { output -> output.write(request.bodyBytes) }
            }

            val status = conn.responseCode
            val dpopNonce = conn.getHeaderField("DPoP-Nonce").orEmpty()
            val stream = if (status in 200..299) conn.inputStream else conn.errorStream
            val body = stream?.use { it.readBytes() } ?: ByteArray(0)
            UploadHttpResponse(status = status, body = body, dpopNonce = dpopNonce)
        } catch (e: Exception) {
            Log.w("UploadHttpExecutor", "HTTP upload step failed", e)
            UploadHttpResponse(status = 0, body = ByteArray(0), dpopNonce = "")
        } finally {
            conn.disconnect()
        }
    }
}

private class CoreUploadBackend(private val manager: UploadManager) : UploadQueueBackend {
    override fun prepareSend(
        conversationId: String,
        stagingDir: String,
        aspectWidth: Long,
        aspectHeight: Long,
    ): String = manager.prepareSend(conversationId, stagingDir, aspectWidth, aspectHeight, null)

    override fun uploadRequest(uploadId: String): UploadStepRequest {
        val req = manager.uploadRequest(uploadId)
        return UploadStepRequest(
            method = req.getMethod().orEmpty(),
            url = req.getURL().orEmpty(),
            contentType = req.getContentType().orEmpty(),
            authorization = req.getAuthorization().orEmpty(),
            dpop = req.getDPoP().orEmpty(),
            bodyPath = req.getBodyPath().orEmpty(),
            bodyBytes = req.getBodyBytes() ?: ByteArray(0),
            stepIndex = req.getStepIndex(),
            totalSteps = req.getTotalSteps(),
        )
    }

    override fun completeUpload(
        uploadId: String,
        status: Long,
        body: ByteArray,
        dpopNonce: String,
    ): Boolean = manager.completeUpload(uploadId, status, body, dpopNonce)

    override fun pendingUploads(): List<PendingUpload> {
        val list = manager.pendingUploads() ?: return emptyList()
        return (0 until list.len().toInt()).mapNotNull { i ->
            val job = list.get(i.toLong()) ?: return@mapNotNull null
            PendingUpload(
                id = job.getID(),
                conversationId = job.getConversationID(),
                state = job.getState(),
                completedSteps = job.getCompletedSteps(),
                totalSteps = job.getTotalSteps(),
                createdAtMs = job.getCreatedAtMs(),
                lastError = job.getLastError(),
            )
        }
    }

    override fun cancelUpload(uploadId: String) = manager.cancelUpload(uploadId)

    override fun attachKeyring(keyring: Keyring?) = manager.attachKeyring(keyring)

    override fun close() = manager.close()
}

// Single process-wide, account-scoped owner of the upload queue used by BOTH
// foreground WaffleStore and background WorkManager UploadWorker.
//
// Invariants:
// 1. At most one UploadManager/uploads.Queue instance exists per active account
//    at any time — foreground and Worker never hold divergent queue snapshots.
// 2. Every account switch or sign-out bumps `generation`, cancels WorkManager
//    work for the previous account, and closes the old backend cleanly.
// 3. Blocking HTTP I/O runs outside the mutex; before calling `completeUpload`,
//    the coordinator re-validates `(did, keyAlias, generation)` and checks that
//    the job was not cancelled while in flight.
// 4. `drainAccount` loops until no runnable jobs remain so work enqueued while
//    a Worker is active is never stranded.
class UploadQueueCoordinator internal constructor(
    private val sessionProvider: suspend () -> SessionRecord?,
    private val persistRotation: suspend (expectedRefreshToken: String, updated: CoreSession, keyAlias: String) -> SessionRecord?,
    private val signOutMatching: suspend (did: String, keyAlias: String) -> Boolean,
    private val scheduleAccountWork: (did: String, keyAlias: String, replace: Boolean) -> Unit,
    private val cancelAccountWork: (did: String) -> Unit,
    private val onPublished: () -> Unit,
    private val backendFactory: UploadBackendFactory,
    private val httpExecutor: UploadHttpExecutor = DefaultUploadHttpExecutor,
    private val errorClassifier: UploadErrorClassifier = CoreUploadErrorClassifier,
) {
    constructor(
        context: Context,
        authRepository: AuthRepository,
        keyringStore: KeyringStore,
        onPublished: () -> Unit,
    ) : this(
        sessionProvider = { authRepository.currentSession() },
        persistRotation = { expectedRefresh, updated, keyAlias ->
            authRepository.persistRotatedSession(expectedRefresh, updated, keyAlias)
        },
        signOutMatching = { did, keyAlias -> authRepository.signOutIfMatching(did, keyAlias) },
        scheduleAccountWork = { did, keyAlias, replace ->
            UploadScheduler.enqueue(context.applicationContext, did, keyAlias, replace = replace)
        },
        cancelAccountWork = { did ->
            UploadScheduler.cancelForAccount(context.applicationContext, did)
        },
        onPublished = onPublished,
        backendFactory = UploadBackendFactory { session, onSessionChanged, onDataChanged ->
            val app = context.applicationContext as? WaffleApplication
            app?.awaitCoreSetup()
            val signer = KeystoreSigner.open(session.keyAlias)
            val cacheDir = AccountScope.cacheDir(context.applicationContext.filesDir, session.did)
            cacheDir.mkdirs()
            val listener = object : Listener {
                override fun sessionChanged(updated: CoreSession?) {
                    if (updated != null) onSessionChanged(updated)
                }

                override fun dataChanged(scope: String?) {
                    onDataChanged(scope.orEmpty())
                }
            }
            val manager = Mobile.newUploadManager(
                session.toCoreSession(),
                signer,
                cacheDir.absolutePath,
                listener,
            )
            runCatching { keyringStore.loadOrCreate(session.did) }
                .onSuccess { manager.attachKeyring(it) }
            CoreUploadBackend(manager)
        },
    )

    enum class DrainOutcome { Completed, Retry, ReauthRequired, Skipped }

    private val mutex = Mutex()
    private var generation: Long = 0L
    private var activeDid: String? = null
    private var activeKeyAlias: String? = null
    private var activeRefreshToken: String = ""
    private var backend: UploadQueueBackend? = null
    private val cancelledIds = mutableSetOf<String>()

    private val _pendingUploads = MutableStateFlow<List<PendingUpload>>(emptyList())
    val pendingUploads: StateFlow<List<PendingUpload>> = _pendingUploads.asStateFlow()

    suspend fun activateAccount(
        session: SessionRecord,
        keyring: Keyring? = null,
        isStillActive: () -> Boolean = { true },
    ) = withContext(Dispatchers.IO) {
        mutex.withLock {
            if (!isStillActive()) return@withLock
            if (activeDid == session.did && activeKeyAlias == session.keyAlias && backend != null) {
                if (keyring != null) backend?.attachKeyring(keyring)
                refreshPendingLocked()
                return@withLock
            }
            teardownLocked()
            generation++
            val opened = runCatching { openBackendLocked(session, generation) }
                .onFailure { logWarn("could not open UploadManager for ${session.did}", it) }
                .getOrNull() ?: return@withLock
            if (!isStillActive()) {
                try { opened.attachKeyring(null) } catch (_: Exception) {}
                try { opened.close() } catch (_: Exception) {}
                return@withLock
            }
            if (keyring != null) opened.attachKeyring(keyring)
            activeDid = session.did
            activeKeyAlias = session.keyAlias
            activeRefreshToken = session.refreshToken
            backend = opened
            refreshPendingLocked()
            if (_pendingUploads.value.any { !it.isFailed }) {
                scheduleAccountWork(session.did, session.keyAlias, false)
            }
        }
    }

    suspend fun onSignedOut() = withContext(Dispatchers.IO) {
        mutex.withLock {
            teardownLocked()
            generation++
        }
    }

    suspend fun onSignedOutIfMatching(did: String, keyAlias: String) = withContext(Dispatchers.IO) {
        mutex.withLock {
            if (activeDid == did && activeKeyAlias == keyAlias) {
                teardownLocked()
                generation++
            }
        }
    }

    suspend fun prepareSend(
        session: SessionRecord,
        conversationId: String,
        stagingDir: File,
        aspectWidth: Long,
        aspectHeight: Long,
    ): Result<String> = withContext(Dispatchers.IO) {
        val current = sessionProvider()
            ?.takeIf { it.did == session.did && it.keyAlias == session.keyAlias }
            ?: session
        mutex.withLock {
            val active = ensureBackendLocked(current).backend
                ?: return@withLock Result.failure<String>(
                    IllegalStateException("Upload manager is not ready."),
                )
            runCatching {
                active.prepareSend(
                    conversationId = conversationId,
                    stagingDir = stagingDir.absolutePath,
                    aspectWidth = aspectWidth,
                    aspectHeight = aspectHeight,
                )
            }.onSuccess { uploadId ->
                cancelledIds.remove(uploadId)
                refreshPendingLocked()
                scheduleAccountWork(current.did, current.keyAlias, false)
            }
        }
    }

    suspend fun cancelUpload(uploadId: String) = withContext(Dispatchers.IO) {
        mutex.withLock {
            cancelledIds.add(uploadId)
            val active = backend ?: return@withLock
            try {
                active.cancelUpload(uploadId)
            } catch (e: Exception) {
                logWarn("could not cancel upload $uploadId", e)
            }
            refreshPendingLocked()
        }
    }

    suspend fun nudgePendingUploads(session: SessionRecord) = withContext(Dispatchers.IO) {
        val current = sessionProvider()
            ?.takeIf { it.did == session.did && it.keyAlias == session.keyAlias }
            ?: session
        mutex.withLock {
            if (ensureBackendLocked(current).backend == null) return@withLock
            refreshPendingLocked()
            if (_pendingUploads.value.any { !it.isFailed }) {
                // Never use REPLACE: cancelling an in-flight Worker wastes the active step.
                scheduleAccountWork(current.did, current.keyAlias, false)
            }
        }
    }

    suspend fun refreshPending(): List<PendingUpload> = withContext(Dispatchers.IO) {
        mutex.withLock {
            refreshPendingLocked()
            _pendingUploads.value
        }
    }

    /// Drains all runnable (non-failed) pending uploads for `(targetDid, targetKeyAlias)`
    /// using the single shared backend. Revalidates the persisted session before every
    /// step and loops until no runnable jobs remain.
    suspend fun drainAccount(targetDid: String, targetKeyAlias: String): DrainOutcome =
        withContext(Dispatchers.IO) {
            var anyCompleted = false
            val nonceRetriesByJob = mutableMapOf<String, Int>()

            while (true) {
                val persisted = sessionProvider()
                if (persisted == null || persisted.did != targetDid || persisted.keyAlias != targetKeyAlias) {
                    mutex.withLock {
                        if (activeDid == targetDid && activeKeyAlias == targetKeyAlias) {
                            teardownLocked()
                            generation++
                        }
                    }
                    return@withContext DrainOutcome.Skipped
                }

                // Step 1: Under lock, pick the next runnable job and mint a fresh request.
                val stepPrep = mutex.withLock {
                    val opened = ensureBackendLocked(persisted)
                    val active = opened.backend ?: return@withLock StepPrep.Failure(
                        if (opened.permanentError) DrainOutcome.Skipped else DrainOutcome.Retry,
                    )
                    val gen = generation
                    refreshPendingLocked()
                    val nextJob = _pendingUploads.value.firstOrNull { !it.isFailed && it.id !in cancelledIds }
                        ?: return@withLock StepPrep.Done
                    try {
                        val req = active.uploadRequest(nextJob.id)
                        StepPrep.Ready(jobId = nextJob.id, generation = gen, request = req)
                    } catch (e: Exception) {
                        if (errorClassifier.isReauthRequired(e)) {
                            StepPrep.Failure(DrainOutcome.ReauthRequired)
                        } else {
                            logWarn("uploadRequest failed for ${nextJob.id}", e)
                            StepPrep.Failure(DrainOutcome.Retry)
                        }
                    }
                }

                when (stepPrep) {
                    is StepPrep.Done -> {
                        if (anyCompleted) onPublished()
                        return@withContext DrainOutcome.Completed
                    }
                    is StepPrep.Failure -> {
                        if (stepPrep.outcome == DrainOutcome.ReauthRequired) {
                            val signedOut = signOutMatching(targetDid, targetKeyAlias)
                            if (signedOut) onSignedOutIfMatching(targetDid, targetKeyAlias)
                        }
                        return@withContext stepPrep.outcome
                    }
                    is StepPrep.Ready -> {
                        // Step 2: Execute HTTP outside the mutex so foreground UI and cancel remain responsive.
                        val resp = httpExecutor.execute(stepPrep.request)

                        // Re-check persisted session before committing the step result.
                        val stillValid = sessionProvider()
                        if (stillValid == null || stillValid.did != targetDid || stillValid.keyAlias != targetKeyAlias) {
                            return@withContext DrainOutcome.Skipped
                        }

                        // Step 3: Under lock, verify generation and cancellation before CompleteUpload.
                        val stepOutcome = mutex.withLock {
                            val active = backend
                            if (active == null ||
                                generation != stepPrep.generation ||
                                activeDid != targetDid ||
                                activeKeyAlias != targetKeyAlias
                            ) {
                                return@withLock StepCommit.Aborted
                            }
                            if (stepPrep.jobId in cancelledIds) {
                                refreshPendingLocked()
                                return@withLock StepCommit.Continue
                            }
                            try {
                                val done = active.completeUpload(
                                    uploadId = stepPrep.jobId,
                                    status = resp.status.toLong(),
                                    body = resp.body,
                                    dpopNonce = resp.dpopNonce,
                                )
                                refreshPendingLocked()
                                if (done) {
                                    nonceRetriesByJob.remove(stepPrep.jobId)
                                    anyCompleted = true
                                }
                                StepCommit.Continue
                            } catch (e: Exception) {
                                refreshPendingLocked()
                                when {
                                    errorClassifier.isReauthRequired(e) -> StepCommit.ReauthRequired
                                    errorClassifier.isRetryable(e) -> {
                                        val retries = nonceRetriesByJob[stepPrep.jobId] ?: 0
                                        if (resp.dpopNonce.isNotBlank() && retries < 2) {
                                            nonceRetriesByJob[stepPrep.jobId] = retries + 1
                                            StepCommit.Continue
                                        } else {
                                            StepCommit.Retry
                                        }
                                    }
                                    else -> {
                                        // Permanent rejection: core marked job failed in queue.json.
                                        logWarn("upload ${stepPrep.jobId} failed permanently", e)
                                        nonceRetriesByJob.remove(stepPrep.jobId)
                                        StepCommit.Continue
                                    }
                                }
                            }
                        }

                        when (stepOutcome) {
                            StepCommit.Aborted -> return@withContext DrainOutcome.Skipped
                            StepCommit.Retry -> return@withContext DrainOutcome.Retry
                            StepCommit.ReauthRequired -> {
                                val signedOut = signOutMatching(targetDid, targetKeyAlias)
                                if (signedOut) onSignedOutIfMatching(targetDid, targetKeyAlias)
                                return@withContext DrainOutcome.ReauthRequired
                            }
                            StepCommit.Continue -> Unit
                        }
                    }
                }
            }
            @Suppress("UNREACHABLE_CODE")
            DrainOutcome.Completed
        }

    private sealed class StepPrep {
        data object Done : StepPrep()
        data class Failure(val outcome: DrainOutcome) : StepPrep()
        data class Ready(val jobId: String, val generation: Long, val request: UploadStepRequest) : StepPrep()
    }

    private enum class StepCommit { Continue, Retry, ReauthRequired, Aborted }

    private data class BackendOpenResult(
        val backend: UploadQueueBackend?,
        val permanentError: Boolean = false,
    )

    private fun ensureBackendLocked(session: SessionRecord): BackendOpenResult {
        if (activeDid == session.did && activeKeyAlias == session.keyAlias && backend != null) {
            return BackendOpenResult(backend)
        }
        teardownLocked()
        generation++
        val opened = try {
            openBackendLocked(session, generation)
        } catch (e: IllegalStateException) {
            // e.g. missing AndroidKeyStore DPoP key — retrying cannot recover.
            logWarn("permanent failure opening UploadManager for ${session.did}", e)
            return BackendOpenResult(null, permanentError = true)
        } catch (e: Exception) {
            logWarn("could not open UploadManager for ${session.did}", e)
            return BackendOpenResult(null, permanentError = false)
        }
        activeDid = session.did
        activeKeyAlias = session.keyAlias
        activeRefreshToken = session.refreshToken
        backend = opened
        return BackendOpenResult(opened)
    }

    private fun openBackendLocked(session: SessionRecord, expectedGen: Long): UploadQueueBackend {
        val keyAlias = session.keyAlias
        return backendFactory.open(
            session = session,
            onSessionChanged = { updated ->
                val priorRefresh = activeRefreshToken
                val persisted = runBlocking { persistRotation(priorRefresh, updated, keyAlias) }
                if (persisted != null && generation == expectedGen) {
                    activeRefreshToken = persisted.refreshToken
                }
            },
            onDataChanged = { _ ->
                // Coordinator refreshes state synchronously under mutex after every mutation.
            },
        )
    }

    private fun refreshPendingLocked() {
        val active = backend
        _pendingUploads.value = if (active == null) {
            emptyList()
        } else {
            runCatching { active.pendingUploads() }.getOrDefault(emptyList())
        }
    }

    private fun teardownLocked() {
        val previousDid = activeDid
        val old = backend
        backend = null
        activeDid = null
        activeKeyAlias = null
        activeRefreshToken = ""
        cancelledIds.clear()
        _pendingUploads.value = emptyList()
        if (previousDid != null) {
            try { cancelAccountWork(previousDid) } catch (_: Exception) {}
        }
        if (old != null) {
            try { old.attachKeyring(null) } catch (_: Exception) {}
            try { old.close() } catch (_: Exception) {}
        }
    }

    private fun logWarn(message: String, error: Throwable) {
        try {
            Log.w(TAG, message, error)
        } catch (_: RuntimeException) {
            // android.util.Log is stubbed in JVM unit tests.
        }
    }

    private companion object {
        const val TAG = "UploadQueueCoordinator"
    }
}

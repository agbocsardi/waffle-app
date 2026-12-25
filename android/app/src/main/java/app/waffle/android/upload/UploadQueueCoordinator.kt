package app.waffle.android.upload

import android.content.Context
import android.util.Log
import app.waffle.android.WaffleApplication
import app.waffle.android.auth.AuthRepository
import app.waffle.android.auth.KeyringStore
import app.waffle.android.auth.SessionCoordinatorHolder
import app.waffle.android.auth.isUnauthorizedFailure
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
import java.io.FileOutputStream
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
import org.json.JSONObject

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

internal data class InFlightStepRecord(
    val uploadId: String,
    val stepIndex: Long,
) {
    fun toJson(): String = JSONObject().apply {
        put("uploadId", uploadId)
        put("stepIndex", stepIndex)
    }.toString()

    companion object {
        fun fromJson(raw: String): InFlightStepRecord? = runCatching {
            val json = JSONObject(raw)
            val id = json.getString("uploadId")
            val idx = json.getLong("stepIndex")
            if (id.isBlank() || idx < 0L) null else InFlightStepRecord(id, idx)
        }.getOrNull()
    }
}

internal interface InFlightStepStore {
    fun save(did: String, record: InFlightStepRecord)
    fun load(did: String): InFlightStepRecord?
    fun clear(did: String)
}

internal class FileInFlightStepStore(private val filesDir: File) : InFlightStepStore {
    private fun fileFor(did: String): File =
        File(AccountScope.cacheDir(filesDir, did), "uploads-inflight.json")

    override fun save(did: String, record: InFlightStepRecord) {
        val target = fileFor(did)
        target.parentFile?.mkdirs()
        val tmp = File(target.parentFile, "${target.name}.tmp")
        FileOutputStream(tmp).use { out ->
            out.write(record.toJson().encodeToByteArray())
            out.fd.sync()
        }
        if (!tmp.renameTo(target)) {
            target.delete()
            if (!tmp.renameTo(target)) tmp.delete()
        }
    }

    override fun load(did: String): InFlightStepRecord? {
        val file = fileFor(did)
        if (!file.isFile) return null
        return InFlightStepRecord.fromJson(file.readText())
    }

    override fun clear(did: String) {
        fileFor(did).delete()
    }
}

internal object MemoryInFlightStepStore : InFlightStepStore {
    private val map = mutableMapOf<String, InFlightStepRecord>()
    override fun save(did: String, record: InFlightStepRecord) { map[did] = record }
    override fun load(did: String): InFlightStepRecord? = map[did]
    override fun clear(did: String) { map.remove(did) }
}

internal interface UploadQueueBackend {
    fun prepareSend(
        conversationId: String,
        stagingDir: String,
        aspectWidth: Long,
        aspectHeight: Long,
    ): String

    fun uploadRequest(uploadId: String): UploadStepRequest

    fun completeUploadStep(
        uploadId: String,
        stepIndex: Long,
        status: Long,
        body: ByteArray,
        dpopNonce: String,
    ): Boolean

    fun retryUpload(uploadId: String)

    fun pendingUploads(): List<PendingUpload>

    fun cancelUpload(uploadId: String)

    fun attachKeyring(keyring: Keyring?)

    fun close()
}

internal fun interface UploadBackendFactory {
    fun open(
        session: SessionRecord,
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

    override fun completeUploadStep(
        uploadId: String,
        stepIndex: Long,
        status: Long,
        body: ByteArray,
        dpopNonce: String,
    ): Boolean = manager.completeUploadStep(uploadId, stepIndex, status, body, dpopNonce)

    override fun retryUpload(uploadId: String) = manager.retryUpload(uploadId)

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
// foreground WaffleStore and background WorkManager UploadWorker, backed by
// the shared SessionCoordinator (no independent refresh authority).
class UploadQueueCoordinator internal constructor(
    private val sessionProvider: suspend () -> SessionRecord?,
    private val signOutMatching: suspend (did: String, keyAlias: String) -> Boolean,
    private val scheduleAccountWork: (did: String, keyAlias: String, replace: Boolean) -> Unit,
    private val cancelAccountWork: (did: String) -> Unit,
    private val onPublished: () -> Unit,
    private val backendFactory: UploadBackendFactory,
    private val httpExecutor: UploadHttpExecutor = DefaultUploadHttpExecutor,
    private val errorClassifier: UploadErrorClassifier = CoreUploadErrorClassifier,
    private val inFlightStore: InFlightStepStore = MemoryInFlightStepStore,
    private val refreshCoordinatorSession: suspend (did: String, keyAlias: String, rejectedAccessToken: String?) -> Boolean = { _, _, _ -> false },
) {
    constructor(
        context: Context,
        authRepository: AuthRepository,
        sessionCoordinatorHolder: SessionCoordinatorHolder,
        keyringStore: KeyringStore,
        onPublished: () -> Unit,
    ) : this(
        sessionProvider = { authRepository.currentSession() },
        signOutMatching = { did, keyAlias -> authRepository.signOutIfMatching(did, keyAlias) },
        scheduleAccountWork = { did, keyAlias, replace ->
            UploadScheduler.enqueue(context.applicationContext, did, keyAlias, replace = replace)
        },
        cancelAccountWork = { did ->
            UploadScheduler.cancelForAccount(context.applicationContext, did)
        },
        onPublished = onPublished,
        backendFactory = UploadBackendFactory { session, onDataChanged ->
            val app = context.applicationContext as? WaffleApplication
            app?.awaitCoreSetup()
            val coord = runBlocking { sessionCoordinatorHolder.acquire(session) }
                ?: throw IllegalStateException("Session is no longer active.")
            val cacheDir = AccountScope.cacheDir(context.applicationContext.filesDir, session.did)
            cacheDir.mkdirs()
            val listener = object : Listener {
                override fun sessionChanged(updated: CoreSession?) {
                    // SessionCoordinatorHolder's listener owns session persistence.
                }

                override fun dataChanged(scope: String?) {
                    onDataChanged(scope.orEmpty())
                }
            }
            val manager = Mobile.newUploadManagerWithCoordinator(
                coord,
                cacheDir.absolutePath,
                listener,
            )
            if (keyringStore.hasLocalKeyring(session.did)) {
                runCatching { keyringStore.loadExisting(session.did) }
                    .onSuccess { manager.attachKeyring(it) }
            }
            CoreUploadBackend(manager)
        },
        inFlightStore = FileInFlightStepStore(context.applicationContext.filesDir),
        refreshCoordinatorSession = { did, keyAlias, rejectedAccessToken ->
            sessionCoordinatorHolder.refreshRejectedTokenFor(did, keyAlias, rejectedAccessToken)
        },
    )

    enum class DrainOutcome { Completed, Retry, ReauthRequired, Skipped }

    private val mutex = Mutex()
    private var generation: Long = 0L
    private var activeDid: String? = null
    private var activeKeyAlias: String? = null
    private var backend: UploadQueueBackend? = null
    private val cancelledIds = mutableSetOf<String>()

    private val _pendingUploads = MutableStateFlow<List<PendingUpload>>(emptyList())
    val pendingUploads: StateFlow<List<PendingUpload>> = _pendingUploads.asStateFlow()

    suspend fun activateAccount(
        session: SessionRecord,
        keyring: Keyring? = null,
        isStillActive: () -> Boolean = { true },
    ) = withContext(Dispatchers.IO) {
        val persisted = sessionProvider()
        if (persisted == null || persisted.did != session.did || persisted.keyAlias != session.keyAlias) {
            return@withContext
        }
        mutex.withLock {
            if (!isStillActive()) return@withLock
            if (!matchesSession(sessionProvider(), persisted)) return@withLock
            if (activeDid == persisted.did && activeKeyAlias == persisted.keyAlias && backend != null) {
                if (keyring != null) backend?.attachKeyring(keyring)
                refreshPendingLocked()
                return@withLock
            }
            teardownLocked()
            generation++
            val opened = runCatching { openBackendLocked(persisted) }
                .onFailure { logWarn("could not open UploadManager for ${persisted.did}", it) }
                .getOrNull() ?: return@withLock
            if (!isStillActive() || !matchesSession(sessionProvider(), persisted)) {
                try { opened.attachKeyring(null) } catch (_: Exception) {}
                try { opened.close() } catch (_: Exception) {}
                return@withLock
            }
            if (keyring != null) opened.attachKeyring(keyring)
            activeDid = persisted.did
            activeKeyAlias = persisted.keyAlias
            backend = opened
            refreshPendingLocked()
            if (_pendingUploads.value.any { !it.isFailed }) {
                scheduleAccountWork(persisted.did, persisted.keyAlias, false)
            }
        }
    }

    suspend fun attachKeyringIfMatching(did: String, keyAlias: String, keyring: Keyring?) =
        withContext(Dispatchers.IO) {
            mutex.withLock {
                if (activeDid == did && activeKeyAlias == keyAlias) {
                    backend?.attachKeyring(keyring)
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

    /// Requires persisted session to still match `(session.did, session.keyAlias)`;
    /// never falls back to a stale caller session after sign-out or account switch.
    suspend fun prepareSend(
        session: SessionRecord,
        conversationId: String,
        stagingDir: File,
        aspectWidth: Long,
        aspectHeight: Long,
    ): Result<String> = withContext(Dispatchers.IO) {
        val current = sessionProvider()
        if (current == null || current.did != session.did || current.keyAlias != session.keyAlias) {
            return@withContext Result.failure(
                IllegalStateException("Session is no longer active. Sign in again."),
            )
        }
        mutex.withLock {
            if (!matchesSession(sessionProvider(), current)) {
                return@withLock Result.failure(
                    IllegalStateException("Session is no longer active. Sign in again."),
                )
            }
            val active = ensureBackendLocked(current).backend
                ?: return@withLock Result.failure<String>(
                    IllegalStateException("Upload manager is not ready."),
                )
            val attemptPrepare: () -> Result<String> = {
                runCatching {
                    active.prepareSend(
                        conversationId = conversationId,
                        stagingDir = stagingDir.absolutePath,
                        aspectWidth = aspectWidth,
                        aspectHeight = aspectHeight,
                    )
                }
            }
            var prepared = attemptPrepare()
            if (prepared.isFailure) {
                val err = prepared.exceptionOrNull()
                if (err is Exception && isUnauthorizedFailure(err) &&
                    !errorClassifier.isReauthRequired(err)
                ) {
                    val refreshed = try {
                        refreshCoordinatorSession(current.did, current.keyAlias, current.accessToken)
                    } catch (refreshErr: Exception) {
                        return@withLock Result.failure(refreshErr)
                    }
                    if (refreshed) {
                        if (!matchesSession(sessionProvider(), current)) {
                            return@withLock Result.failure(
                                IllegalStateException("Session is no longer active. Sign in again."),
                            )
                        }
                        prepared = attemptPrepare()
                    }
                }
            }
            if (prepared.isSuccess && !matchesSession(sessionProvider(), current)) {
                prepared.getOrNull()?.let { id -> runCatching { active.cancelUpload(id) } }
                refreshPendingLocked()
                return@withLock Result.failure(
                    IllegalStateException("Session is no longer active. Sign in again."),
                )
            }
            prepared.onSuccess { uploadId ->
                cancelledIds.remove(uploadId)
                refreshPendingLocked()
                scheduleAccountWork(current.did, current.keyAlias, false)
            }
        }
    }

    /// Calls core's RetryUpload to reset a failed upload job and re-enqueues
    /// background WorkManager transfer.
    suspend fun retryUpload(session: SessionRecord, uploadId: String): Result<Unit> =
        withContext(Dispatchers.IO) {
            val current = sessionProvider()
            if (current == null || current.did != session.did || current.keyAlias != session.keyAlias) {
                return@withContext Result.failure(
                    IllegalStateException("Session is no longer active. Sign in again."),
                )
            }
            mutex.withLock {
                if (!matchesSession(sessionProvider(), current)) {
                    return@withLock Result.failure(
                        IllegalStateException("Session is no longer active. Sign in again."),
                    )
                }
                val active = ensureBackendLocked(current).backend
                    ?: return@withLock Result.failure(IllegalStateException("Upload manager is not ready."))
                runCatching {
                    active.retryUpload(uploadId)
                }.onSuccess {
                    inFlightStore.clear(current.did)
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
        if (current == null || current.did != session.did || current.keyAlias != session.keyAlias) {
            return@withContext
        }
        mutex.withLock {
            if (!matchesSession(sessionProvider(), current)) return@withLock
            if (ensureBackendLocked(current).backend == null) return@withLock
            refreshPendingLocked()
            if (_pendingUploads.value.any { !it.isFailed }) {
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
    /// using the single shared backend and step-aware CompleteUploadStep.
    suspend fun drainAccount(targetDid: String, targetKeyAlias: String): DrainOutcome =
        withContext(Dispatchers.IO) {
            var anyCompleted = false
            val nonceRetriesByJob = mutableMapOf<String, Int>()
            val invalidTokenRetriesByJob = mutableMapOf<String, Int>()
            // Defensive spin guard: if a non-retryable completion error leaves
            // a job non-failed at the same step, stop retrying it in this run.
            val abortedJobsThisRun = mutableSetOf<String>()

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

                val stepPrep = mutex.withLock {
                    if (!matchesSession(sessionProvider(), persisted)) {
                        if (activeDid == targetDid && activeKeyAlias == targetKeyAlias) {
                            teardownLocked()
                            generation++
                        }
                        return@withLock StepPrep.Failure(DrainOutcome.Skipped)
                    }
                    val opened = ensureBackendLocked(persisted)
                    val active = opened.backend ?: return@withLock StepPrep.Failure(
                        if (opened.permanentError) DrainOutcome.Skipped else DrainOutcome.Retry,
                    )
                    val gen = generation
                    refreshPendingLocked()
                    val nextJob = _pendingUploads.value.firstOrNull {
                        !it.isFailed && it.id !in cancelledIds && it.id !in abortedJobsThisRun
                    } ?: return@withLock StepPrep.Done
                    try {
                        val req = active.uploadRequest(nextJob.id)
                        inFlightStore.save(targetDid, InFlightStepRecord(nextJob.id, req.stepIndex))
                        StepPrep.Ready(
                            jobId = nextJob.id,
                            stepIndex = req.stepIndex,
                            generation = gen,
                            request = req,
                        )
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
                        val resp = httpExecutor.execute(stepPrep.request)

                        val stillValid = sessionProvider()
                        if (stillValid == null || stillValid.did != targetDid || stillValid.keyAlias != targetKeyAlias) {
                            inFlightStore.clear(targetDid)
                            return@withContext DrainOutcome.Skipped
                        }

                        // Use persisted expected step metadata when available.
                        val expectedStep = inFlightStore.load(targetDid)
                            ?.takeIf { it.uploadId == stepPrep.jobId }
                            ?.stepIndex
                            ?: stepPrep.stepIndex

                        val stepOutcome = mutex.withLock {
                            val active = backend
                            if (active == null ||
                                generation != stepPrep.generation ||
                                activeDid != targetDid ||
                                activeKeyAlias != targetKeyAlias
                            ) {
                                inFlightStore.clear(targetDid)
                                return@withLock StepCommit.Aborted
                            }
                            if (stepPrep.jobId in cancelledIds) {
                                inFlightStore.clear(targetDid)
                                refreshPendingLocked()
                                return@withLock StepCommit.Continue
                            }
                            try {
                                val done = active.completeUploadStep(
                                    uploadId = stepPrep.jobId,
                                    stepIndex = expectedStep,
                                    status = resp.status.toLong(),
                                    body = resp.body,
                                    dpopNonce = resp.dpopNonce,
                                )
                                inFlightStore.clear(targetDid)
                                refreshPendingLocked()
                                nonceRetriesByJob.remove(stepPrep.jobId)
                                invalidTokenRetriesByJob.remove(stepPrep.jobId)
                                if (done) {
                                    anyCompleted = true
                                }
                                StepCommit.Continue
                            } catch (e: Exception) {
                                inFlightStore.clear(targetDid)
                                refreshPendingLocked()
                                when {
                                    errorClassifier.isReauthRequired(e) -> StepCommit.ReauthRequired
                                    errorClassifier.isRetryable(e) -> {
                                        val nonceChallenge = isDpopNonceChallenge(resp.body)
                                        val errorName = xrpcErrorName(resp.body)
                                        val explicitTokenFailure = resp.status == 401 &&
                                            !nonceChallenge &&
                                            (errorName != null || resp.dpopNonce.isBlank() || resp.body.isNotEmpty())
                                        if (explicitTokenFailure) {
                                            // Explicit invalid_token wins even when the
                                            // response also carries a DPoP-Nonce header.
                                            val count = invalidTokenRetriesByJob[stepPrep.jobId] ?: 0
                                            if (count == 0) {
                                                invalidTokenRetriesByJob[stepPrep.jobId] = 1
                                                StepCommit.RefreshAndRetry
                                            } else {
                                                StepCommit.ReauthRequired
                                            }
                                        } else if (nonceChallenge || resp.dpopNonce.isNotBlank()) {
                                            val retries = nonceRetriesByJob[stepPrep.jobId] ?: 0
                                            if (retries < 2) {
                                                nonceRetriesByJob[stepPrep.jobId] = retries + 1
                                                StepCommit.Continue
                                            } else {
                                                StepCommit.Retry
                                            }
                                        } else {
                                            StepCommit.Retry
                                        }
                                    }
                                    else -> {
                                        logWarn("upload ${stepPrep.jobId} failed permanently", e)
                                        nonceRetriesByJob.remove(stepPrep.jobId)
                                        invalidTokenRetriesByJob.remove(stepPrep.jobId)
                                        // Spin guard: even if backend did not mark state=="failed",
                                        // do not loop on this job in this drain run.
                                        abortedJobsThisRun.add(stepPrep.jobId)
                                        StepCommit.Continue
                                    }
                                }
                            }
                        }

                        when (stepOutcome) {
                            StepCommit.Aborted -> return@withContext DrainOutcome.Skipped
                            StepCommit.Retry -> return@withContext DrainOutcome.Retry
                            StepCommit.RefreshAndRetry -> {
                                val refreshResult = runCatching {
                                    refreshCoordinatorSession(
                                        targetDid,
                                        targetKeyAlias,
                                        accessTokenFromAuthorization(stepPrep.request.authorization),
                                    )
                                }
                                val refreshErr = refreshResult.exceptionOrNull()
                                if (refreshErr != null) {
                                    if (refreshErr is Exception && errorClassifier.isReauthRequired(refreshErr)) {
                                        val signedOut = signOutMatching(targetDid, targetKeyAlias)
                                        if (signedOut) onSignedOutIfMatching(targetDid, targetKeyAlias)
                                        return@withContext DrainOutcome.ReauthRequired
                                    }
                                    return@withContext DrainOutcome.Retry
                                }
                                if (refreshResult.getOrDefault(false)) {
                                    // Coordinator rotated the session; retry the same step once.
                                } else {
                                    // Token was rejected as invalid and no refresh happened.
                                    val signedOut = signOutMatching(targetDid, targetKeyAlias)
                                    if (signedOut) onSignedOutIfMatching(targetDid, targetKeyAlias)
                                    return@withContext DrainOutcome.ReauthRequired
                                }
                            }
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
        data class Ready(
            val jobId: String,
            val stepIndex: Long,
            val generation: Long,
            val request: UploadStepRequest,
        ) : StepPrep()
    }

    private enum class StepCommit { Continue, Retry, RefreshAndRetry, ReauthRequired, Aborted }

    private data class BackendOpenResult(
        val backend: UploadQueueBackend?,
        val permanentError: Boolean = false,
    )

    private fun matchesSession(candidate: SessionRecord?, target: SessionRecord): Boolean =
        candidate != null && candidate.did == target.did && candidate.keyAlias == target.keyAlias

    private fun ensureBackendLocked(session: SessionRecord): BackendOpenResult {
        if (activeDid == session.did && activeKeyAlias == session.keyAlias && backend != null) {
            return BackendOpenResult(backend)
        }
        teardownLocked()
        generation++
        val opened = try {
            openBackendLocked(session)
        } catch (e: IllegalStateException) {
            logWarn("permanent failure opening UploadManager for ${session.did}", e)
            return BackendOpenResult(null, permanentError = true)
        } catch (e: Exception) {
            logWarn("could not open UploadManager for ${session.did}", e)
            return BackendOpenResult(null, permanentError = false)
        }
        activeDid = session.did
        activeKeyAlias = session.keyAlias
        backend = opened
        return BackendOpenResult(opened)
    }

    private fun openBackendLocked(session: SessionRecord): UploadQueueBackend =
        backendFactory.open(
            session = session,
            onDataChanged = { _ -> },
        )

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
        cancelledIds.clear()
        _pendingUploads.value = emptyList()
        if (previousDid != null) {
            inFlightStore.clear(previousDid)
            try { cancelAccountWork(previousDid) } catch (_: Exception) {}
        }
        if (old != null) {
            try { old.attachKeyring(null) } catch (_: Exception) {}
            try { old.close() } catch (_: Exception) {}
        }
    }

    private fun isDpopNonceChallenge(body: ByteArray): Boolean {
        if (body.isEmpty()) return false
        val text = runCatching { body.toString(Charsets.UTF_8) }.getOrDefault("")
        return text.contains("use_dpop_nonce")
    }

    private fun xrpcErrorName(body: ByteArray): String? {
        if (body.isEmpty()) return null
        return runCatching {
            val text = body.toString(Charsets.UTF_8)
            val json = JSONObject(text)
            json.optString("error").takeIf { it.isNotBlank() }
        }.getOrNull()
    }

    private fun accessTokenFromAuthorization(header: String): String? {
        val trimmed = header.trim()
        if (trimmed.isEmpty()) return null
        if (trimmed.startsWith("DPoP ", ignoreCase = true)) {
            return trimmed.substring(5).trim().takeIf { it.isNotBlank() }
        }
        return trimmed.split(' ', limit = 2).getOrNull(1)?.trim()?.takeIf { it.isNotBlank() }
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

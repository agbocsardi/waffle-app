package app.waffle.android.upload

import android.content.Context
import android.util.Log
import androidx.work.BackoffPolicy
import androidx.work.Constraints
import androidx.work.CoroutineWorker
import androidx.work.Data
import androidx.work.ExistingWorkPolicy
import androidx.work.NetworkType
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.WorkManager
import androidx.work.WorkerParameters
import app.waffle.android.WaffleApplication
import app.waffle.android.auth.KeystoreSigner
import app.waffle.android.data.AccountScope
import app.waffle.core.mobile.HTTPRequest
import app.waffle.core.mobile.Listener
import app.waffle.core.mobile.Mobile
import app.waffle.core.mobile.Session as CoreSession
import java.io.File
import java.io.FileInputStream
import java.net.HttpURLConnection
import java.net.URL
import java.util.concurrent.TimeUnit
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withContext

object UploadScheduler {
    internal const val KEY_ACCOUNT_DID = "account_did"

    fun workNameForAccount(did: String): String =
        "sippy-upload-${AccountScope.accountKey(did)}"

    fun enqueue(context: Context, accountDid: String) {
        if (accountDid.isBlank()) return
        val constraints = Constraints.Builder()
            .setRequiredNetworkType(NetworkType.CONNECTED)
            .build()
        val request = OneTimeWorkRequestBuilder<UploadWorker>()
            .setConstraints(constraints)
            .setBackoffCriteria(BackoffPolicy.EXPONENTIAL, 15L, TimeUnit.SECONDS)
            .setInputData(Data.Builder().putString(KEY_ACCOUNT_DID, accountDid).build())
            .build()
        WorkManager.getInstance(context.applicationContext)
            .enqueueUniqueWork(
                workNameForAccount(accountDid),
                ExistingWorkPolicy.KEEP,
                request,
            )
    }
}

// UploadWorker drives the core's resumable UploadManager in the background via
// WorkManager. Each step requests a fresh just-in-time DPoP proof from Go,
// streams sealed blob files directly from disk without buffering whole clips in
// RAM, and reports exact HTTP status/body/DPoP-Nonce back to CompleteUpload.
class UploadWorker(
    appContext: Context,
    params: WorkerParameters,
) : CoroutineWorker(appContext, params) {

    override suspend fun doWork(): Result = withContext(Dispatchers.IO) {
        val app = applicationContext as? WaffleApplication ?: return@withContext Result.failure()
        val targetDid = inputData.getString(UploadScheduler.KEY_ACCOUNT_DID)?.trim().orEmpty()
        if (targetDid.isEmpty()) return@withContext Result.success()

        val session = app.authRepository.currentSession()
        if (session == null || session.did != targetDid) {
            // Account signed out or switched: never touch another account's queue.
            return@withContext Result.success()
        }

        app.awaitCoreSetup()
        val signer = runCatching { KeystoreSigner.open(session.keyAlias) }
            .onFailure { Log.w(TAG, "could not open KeystoreSigner for upload", it) }
            .getOrNull() ?: return@withContext Result.failure()

        val cacheDir = AccountScope.cacheDir(app.filesDir, session.did)
        cacheDir.mkdirs()

        val listener = object : Listener {
            override fun sessionChanged(updated: CoreSession?) {
                if (updated == null) return
                runBlocking {
                    app.authRepository.persistRotatedSession(updated, session.keyAlias)
                }
            }

            override fun dataChanged(scope: String?) {
                // Foreground store refreshes when active.
            }
        }

        val manager = runCatching {
            Mobile.newUploadManager(
                session.toCoreSession(),
                signer,
                cacheDir.absolutePath,
                listener,
            )
        }.onFailure { Log.w(TAG, "could not open UploadManager in worker", it) }
            .getOrNull() ?: return@withContext Result.retry()

        var anyCompleted = false
        try {
            runCatching { app.keyringStore.loadOrCreate(session.did) }
                .onSuccess { manager.attachKeyring(it) }

            val pending = manager.pendingUploads()
            val jobs = (0 until pending.len().toInt()).mapNotNull { pending.get(it.toLong()) }
            for (job in jobs) {
                if (job.getState() == "failed") continue
                val jobId = job.getID()
                var nonceRetries = 0
                while (true) {
                    val req = try {
                        manager.uploadRequest(jobId)
                    } catch (e: Exception) {
                        if (Mobile.isReauthRequired(e)) {
                            app.authRepository.signOutIfMatching(session.did)
                            return@withContext Result.failure()
                        }
                        Log.w(TAG, "uploadRequest failed for $jobId", e)
                        return@withContext Result.retry()
                    }

                    val resp = executeRequest(req)
                    val done = try {
                        manager.completeUpload(
                            jobId,
                            resp.status.toLong(),
                            resp.body,
                            resp.dpopNonce,
                        )
                    } catch (e: Exception) {
                        if (Mobile.isReauthRequired(e)) {
                            app.authRepository.signOutIfMatching(session.did)
                            return@withContext Result.failure()
                        }
                        if (Mobile.isUploadRetryable(e)) {
                            if (resp.dpopNonce.isNotBlank() && nonceRetries < 2) {
                                nonceRetries++
                                continue
                            }
                            return@withContext Result.retry()
                        }
                        Log.w(TAG, "upload $jobId failed permanently", e)
                        break
                    }
                    nonceRetries = 0
                    if (done) {
                        anyCompleted = true
                        break
                    }
                }
            }
            if (anyCompleted) {
                app.store.syncNow()
            } else {
                app.store.refresh()
            }
            Result.success()
        } finally {
            try { manager.attachKeyring(null) } catch (_: Exception) {}
            try { manager.close() } catch (_: Exception) {}
        }
    }

    private data class HttpResult(
        val status: Int,
        val body: ByteArray,
        val dpopNonce: String,
    )

    private fun executeRequest(req: HTTPRequest): HttpResult {
        val conn = (URL(req.getURL()).openConnection() as HttpURLConnection)
        return try {
            conn.requestMethod = req.getMethod().ifBlank { "POST" }
            conn.doOutput = true
            conn.connectTimeout = 30_000
            conn.readTimeout = 60_000
            conn.setRequestProperty("Content-Type", req.getContentType())
            conn.setRequestProperty("Authorization", req.getAuthorization())
            conn.setRequestProperty("DPoP", req.getDPoP())

            val bodyPath = req.getBodyPath().orEmpty()
            if (bodyPath.isNotBlank()) {
                val file = File(bodyPath)
                conn.setFixedLengthStreamingMode(file.length())
                FileInputStream(file).use { input ->
                    conn.outputStream.use { output -> input.copyTo(output) }
                }
            } else {
                val bytes = req.getBodyBytes() ?: ByteArray(0)
                conn.setFixedLengthStreamingMode(bytes.size.toLong())
                conn.outputStream.use { output -> output.write(bytes) }
            }

            val status = conn.responseCode
            val dpopNonce = conn.getHeaderField("DPoP-Nonce").orEmpty()
            val stream = if (status in 200..299) conn.inputStream else conn.errorStream
            val body = stream?.use { it.readBytes() } ?: ByteArray(0)
            HttpResult(status = status, body = body, dpopNonce = dpopNonce)
        } catch (e: Exception) {
            Log.w(TAG, "HTTP upload step failed", e)
            HttpResult(status = 0, body = ByteArray(0), dpopNonce = "")
        } finally {
            conn.disconnect()
        }
    }

    private companion object {
        const val TAG = "UploadWorker"
    }
}

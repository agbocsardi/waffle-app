package app.waffle.android.upload

import android.content.Context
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
import app.waffle.android.data.AccountScope
import java.util.concurrent.TimeUnit

object UploadScheduler {
    internal const val KEY_ACCOUNT_DID = "account_did"
    internal const val KEY_KEY_ALIAS = "key_alias"

    fun workNameForAccount(did: String): String =
        "sippy-upload-${AccountScope.accountKey(did)}"

    /// Enqueues unique account upload work. Uses APPEND_OR_REPLACE by default
    /// so an enqueue arriving while a Worker is already running is never
    /// silently dropped (unlike KEEP).
    fun enqueue(
        context: Context,
        accountDid: String,
        keyAlias: String,
        replace: Boolean = false,
    ) {
        if (accountDid.isBlank() || keyAlias.isBlank()) return
        val constraints = Constraints.Builder()
            .setRequiredNetworkType(NetworkType.CONNECTED)
            .build()
        val request = OneTimeWorkRequestBuilder<UploadWorker>()
            .setConstraints(constraints)
            .setBackoffCriteria(BackoffPolicy.EXPONENTIAL, 15L, TimeUnit.SECONDS)
            .setInputData(
                Data.Builder()
                    .putString(KEY_ACCOUNT_DID, accountDid)
                    .putString(KEY_KEY_ALIAS, keyAlias)
                    .build(),
            )
            .build()
        val policy = if (replace) ExistingWorkPolicy.REPLACE else ExistingWorkPolicy.APPEND_OR_REPLACE
        WorkManager.getInstance(context.applicationContext)
            .enqueueUniqueWork(workNameForAccount(accountDid), policy, request)
    }

    fun cancelForAccount(context: Context, accountDid: String) {
        if (accountDid.isBlank()) return
        WorkManager.getInstance(context.applicationContext)
            .cancelUniqueWork(workNameForAccount(accountDid))
    }
}

// UploadWorker delegates every queue read/mutation to WaffleApplication's
// single UploadQueueCoordinator so foreground UI and background WorkManager
// never hold divergent UploadManager/uploads.Queue instances.
class UploadWorker(
    appContext: Context,
    params: WorkerParameters,
) : CoroutineWorker(appContext, params) {

    override suspend fun doWork(): Result {
        val app = applicationContext as? WaffleApplication ?: return Result.failure()
        val targetDid = inputData.getString(UploadScheduler.KEY_ACCOUNT_DID)?.trim().orEmpty()
        val targetKeyAlias = inputData.getString(UploadScheduler.KEY_KEY_ALIAS)?.trim().orEmpty()
        if (targetDid.isEmpty() || targetKeyAlias.isEmpty()) return Result.success()

        return when (app.uploadQueueCoordinator.drainAccount(targetDid, targetKeyAlias)) {
            UploadQueueCoordinator.DrainOutcome.Completed,
            UploadQueueCoordinator.DrainOutcome.Skipped,
            -> Result.success()
            UploadQueueCoordinator.DrainOutcome.Retry -> Result.retry()
            UploadQueueCoordinator.DrainOutcome.ReauthRequired -> Result.failure()
        }
    }
}

package app.waffle.android.data

// Conversation start/accept flows exposed by the store, kept free of Android
// and gomobile types so the input handling, navigation target, and error
// propagation are unit-testable.
internal interface ConversationInviteActions {
    suspend fun startDirect(handleOrDID: String): Result<Conversation>

    suspend fun acceptInvitation(conversationID: String): Result<Conversation>
}

sealed interface InviteResult {
    data class Opened(val conversationId: String) : InviteResult

    data class Failed(val message: String) : InviteResult
}

internal class ConversationInviteFlow(private val actions: ConversationInviteActions) {
    suspend fun startDirect(input: String): InviteResult {
        val handle = normalizeHandleInput(input)
        if (handle.isEmpty()) {
            return InviteResult.Failed("Enter a handle to start a conversation.")
        }
        return run(
            action = { actions.startDirect(handle) },
            fallback = "Couldn’t start the conversation.",
        )
    }

    suspend fun acceptInvitation(input: String): InviteResult {
        val invitation = normalizeInvitationInput(input)
        if (invitation.isEmpty()) {
            return InviteResult.Failed("Paste an invitation link to join.")
        }
        return run(
            action = { actions.acceptInvitation(invitation) },
            fallback = "Couldn’t accept the invitation.",
        )
    }

    private suspend fun run(
        action: suspend () -> Result<Conversation>,
        fallback: String,
    ): InviteResult {
        val result = runCatching { action() }.getOrElse { err ->
            return InviteResult.Failed(inviteErrorMessage(err, fallback))
        }
        return result.fold(
            onSuccess = { InviteResult.Opened(it.id) },
            onFailure = { InviteResult.Failed(inviteErrorMessage(it, fallback)) },
        )
    }
}

internal fun normalizeHandleInput(raw: String): String =
    raw.trim().removePrefix("@").trim()

internal fun normalizeInvitationInput(raw: String): String {
    val trimmed = raw.trim()
    if (trimmed.isEmpty()) return ""
    // Shared text may wrap the space URI in a sentence; the URI itself is the
    // invitation.
    return trimmed.split(WHITESPACE).firstOrNull { it.startsWith("at://") } ?: trimmed
}

internal fun inviteErrorMessage(error: Throwable, fallback: String): String =
    error.message?.takeIf { it.isNotBlank() } ?: fallback

private val WHITESPACE = Regex("\\s+")

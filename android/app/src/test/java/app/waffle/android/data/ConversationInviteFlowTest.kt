package app.waffle.android.data

import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class ConversationInviteFlowTest {
    private val existingDirect = conversation("at://did:plc:alice/space/app.sippy.temp.conversation/abc")
    private val acceptedDirect = conversation("at://did:plc:alice/space/app.sippy.temp.conversation/xyz")

    private class FakeActions(
        var start: (String) -> Result<Conversation> = { Result.failure(IllegalStateException("unused")) },
        var accept: (String) -> Result<Conversation> = { Result.failure(IllegalStateException("unused")) },
    ) : ConversationInviteActions {
        val started = mutableListOf<String>()
        val accepted = mutableListOf<String>()

        override suspend fun startDirect(handleOrDID: String): Result<Conversation> {
            started += handleOrDID
            return start(handleOrDID)
        }

        override suspend fun acceptInvitation(conversationID: String): Result<Conversation> {
            accepted += conversationID
            return accept(conversationID)
        }
    }

    @Test
    fun startDirectTrimsHandleAndOpensReturnedConversation() = runBlocking {
        val actions = FakeActions(start = { Result.success(existingDirect) })
        val flow = ConversationInviteFlow(actions)

        val result = flow.startDirect("  @bob.example  ")

        assertEquals(listOf("bob.example"), actions.started)
        assertEquals(InviteResult.Opened(existingDirect.id), result)
    }

    @Test
    fun startDirectReopensExistingConversationWithoutCreatingAnother() = runBlocking {
        val created = mutableListOf<String>()
        val existingByHandle = mutableMapOf<String, Conversation>()
        val actions = FakeActions(
            start = { handle ->
                val conversation = existingByHandle.getOrPut(handle) {
                    created += handle
                    existingDirect
                }
                Result.success(conversation)
            },
        )
        val flow = ConversationInviteFlow(actions)

        val first = flow.startDirect("bob.example")
        val second = flow.startDirect("@bob.example")

        assertEquals(InviteResult.Opened(existingDirect.id), first)
        assertEquals(InviteResult.Opened(existingDirect.id), second)
        assertEquals(listOf("bob.example"), created)
    }

    @Test
    fun startDirectPropagatesBackendErrorWithoutPretendingSuccess() = runBlocking {
        val error = Exception("waffle: cannot start a direct conversation with yourself")
        val actions = FakeActions(start = { Result.failure(error) })
        val flow = ConversationInviteFlow(actions)

        val result = flow.startDirect("alice.example")

        assertEquals(InviteResult.Failed(error.message!!), result)
        assertEquals(listOf("alice.example"), actions.started)
    }

    @Test
    fun startDirectRejectsBlankHandleWithoutCallingBackend() = runBlocking {
        val actions = FakeActions(start = { error("backend must not be called") })
        val flow = ConversationInviteFlow(actions)

        val result = flow.startDirect("   @   ")

        assertEquals(
            InviteResult.Failed("Enter a handle to start a conversation."),
            result,
        )
        assertTrue(actions.started.isEmpty())
    }

    @Test
    fun startDirectConvertsThrownExceptionIntoFailure() = runBlocking {
        val actions = FakeActions(start = { throw IllegalStateException("Your account is still opening. Try again.") })
        val flow = ConversationInviteFlow(actions)

        val result = flow.startDirect("bob.example")

        assertEquals(
            InviteResult.Failed("Your account is still opening. Try again."),
            result,
        )
    }

    @Test
    fun startDirectUsesFallbackWhenErrorHasNoMessage() = runBlocking {
        val actions = FakeActions(start = { Result.failure(RuntimeException()) })
        val flow = ConversationInviteFlow(actions)

        val result = flow.startDirect("bob.example")

        assertEquals(InviteResult.Failed("Couldn’t start the conversation."), result)
    }

    @Test
    fun acceptInvitationTrimsLinkAndOpensConversation() = runBlocking {
        val actions = FakeActions(accept = { Result.success(acceptedDirect) })
        val flow = ConversationInviteFlow(actions)

        val result = flow.acceptInvitation("  ${acceptedDirect.id}\n")

        assertEquals(listOf(acceptedDirect.id), actions.accepted)
        assertEquals(InviteResult.Opened(acceptedDirect.id), result)
    }

    @Test
    fun acceptInvitationExtractsSpaceUriFromSharedText() = runBlocking {
        val actions = FakeActions(accept = { Result.success(acceptedDirect) })
        val flow = ConversationInviteFlow(actions)

        val result = flow.acceptInvitation("Join my conversation ${acceptedDirect.id} on Sippy")

        assertEquals(listOf(acceptedDirect.id), actions.accepted)
        assertEquals(InviteResult.Opened(acceptedDirect.id), result)
    }

    @Test
    fun acceptInvitationIsIdempotentForExistingConversation() = runBlocking {
        val acceptedIDs = mutableListOf<String>()
        val actions = FakeActions(
            accept = { uri ->
                acceptedIDs += uri
                Result.success(acceptedDirect)
            },
        )
        val flow = ConversationInviteFlow(actions)

        val first = flow.acceptInvitation(acceptedDirect.id)
        val second = flow.acceptInvitation(acceptedDirect.id)

        assertEquals(InviteResult.Opened(acceptedDirect.id), first)
        assertEquals(InviteResult.Opened(acceptedDirect.id), second)
        assertEquals(listOf(acceptedDirect.id, acceptedDirect.id), acceptedIDs)
    }

    @Test
    fun acceptInvitationPropagatesPermissionDeniedError() = runBlocking {
        val error = Exception("waffle: not a member of at://did:plc:alice/space/app.sippy.temp.conversation/xyz: permission denied")
        val actions = FakeActions(accept = { Result.failure(error) })
        val flow = ConversationInviteFlow(actions)

        val result = flow.acceptInvitation(acceptedDirect.id)

        assertEquals(InviteResult.Failed(error.message!!), result)
    }

    @Test
    fun acceptInvitationRejectsBlankLinkWithoutCallingBackend() = runBlocking {
        val actions = FakeActions(accept = { error("backend must not be called") })
        val flow = ConversationInviteFlow(actions)

        val result = flow.acceptInvitation(" \n ")

        assertEquals(
            InviteResult.Failed("Paste an invitation link to join."),
            result,
        )
        assertTrue(actions.accepted.isEmpty())
    }

    @Test
    fun normalizeInvitationInputLeavesInvalidInputForCoreValidation() {
        val normalized = normalizeInvitationInput("  not-a-space-uri  ")

        assertEquals("not-a-space-uri", normalized)
        assertFalse(normalized.startsWith("at://"))
    }

    private fun conversation(id: String): Conversation = Conversation(
        id = id,
        title = "Bob",
        kind = Conversation.Kind.Direct,
        members = emptyList(),
        daysMask = 0L,
        sinceMs = 0L,
        latest = null,
    )
}

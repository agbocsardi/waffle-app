package app.waffle.android.auth

import org.junit.Assert.assertEquals
import org.junit.Test

// The app's requested scope is the least-privilege permission set plus opaque
// blob uploads, and the hosted metadata document must declare the same value
// (spec/oauth.md §2).
class OAuthConfigTest {
    @Test
    fun requestsTheDraftPermissionSetAndBlobUpload() {
        assertEquals(
            "atproto include:app.sippy.temp.authBasic blob:application/octet-stream",
            OAuthConfig.SCOPE,
        )
    }
}

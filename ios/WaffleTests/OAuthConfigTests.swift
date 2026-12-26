import Testing
@testable import Waffle

// The app's requested scope is the least-privilege permission set plus opaque
// blob uploads, and the hosted metadata document must declare the same value
// (spec/oauth.md §2).
@Test func nativeClientRequestsPermissionSetScope() {
    #expect(OAuthConfig.scope == "atproto include:app.sippy.temp.authBasic blob:application/octet-stream")
}

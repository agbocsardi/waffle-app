package app.waffle.android.auth

// OAuthConfig is the one place the Android client's OAuth identity lives, so
// moving from the development host to the production domain is one edit here
// plus the matching hosted metadata document and manifest app link. The three
// values have to appear byte for byte in
// /waffle/oauth/android/client-metadata.json (as client_id, redirect_uris and
// scope) and REDIRECT_URI is also the app link the Manifest registers.
object OAuthConfig {
    const val CLIENT_ID = "https://agbocsardi.github.io/waffle/oauth/android/client-metadata.json"
    const val REDIRECT_URI = "https://agbocsardi.github.io/waffle/oauth/android/callback"

    // Draft permission set plus opaque encrypted blob uploads (spec/oauth.md §2).
    // transition:generic grants no Spaces permissions, so the client must request
    // this narrower set; its NSID moves with the lexicons after the domain rename.
    const val SCOPE = "atproto include:app.sippy.temp.authBasic blob:application/octet-stream"
}

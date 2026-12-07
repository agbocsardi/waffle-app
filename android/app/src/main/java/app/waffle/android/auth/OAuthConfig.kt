package app.waffle.android.auth

// OAuthConfig is the one place the Android client's OAuth identity lives, so
// moving from the development host to the production domain is one edit here
// plus the matching hosted metadata document and manifest app link. The two
// values have to appear byte for byte in
// /waffle/oauth/android/client-metadata.json (as client_id and redirect_uris)
// and REDIRECT_URI is also the app link the Manifest registers.
object OAuthConfig {
    const val CLIENT_ID = "https://agbocsardi.github.io/waffle/oauth/android/client-metadata.json"
    const val REDIRECT_URI = "https://agbocsardi.github.io/waffle/oauth/android/callback"
}

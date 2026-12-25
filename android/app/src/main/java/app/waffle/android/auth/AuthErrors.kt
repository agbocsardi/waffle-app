package app.waffle.android.auth

// Conservative classification for core/mobile calls that failed because an
// access token was rejected/expired (as opposed to DPoP nonce retry or a
// transport error). Used only to trigger the shared coordinator's single
// force-refresh-and-retry path natively while core exposes no typed 401 error.
internal fun isUnauthorizedFailure(err: Throwable): Boolean {
    val message = (err.message ?: "").lowercase()
    if (message.isBlank()) return false
    return message.contains("status 401") ||
        message.contains("unauthorized") ||
        message.contains("invalid_token") ||
        message.contains("invalidtoken") ||
        message.contains("invalid token") ||
        message.contains("expiredtoken") ||
        message.contains("expired_token") ||
        message.contains("expired token") ||
        message.contains("authenticationrequired")
}

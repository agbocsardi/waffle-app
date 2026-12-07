import Foundation

/// The development OAuth client (spec/oauth.md §2 and §3).
///
/// Waffle is a public native client: the only identity it has is this metadata
/// document URL, and the only thing it must know locally is where the
/// authorization server sends the callback. Both strings change together when
/// the production domain (marque.at) replaces the GitHub Pages host; nothing in
/// the core moves with them.
enum OAuthConfig {
    /// The hosted client metadata document; its `client_id` field repeats it.
    static let clientID = "https://agbocsardi.github.io/waffle/oauth/ios/client-metadata.json"

    /// The registered custom-scheme callback. iOS uses a custom scheme because
    /// universal links need the Associated Domains entitlement, which a free
    /// Apple account cannot sign.
    static let redirectURI = "io.github.agbocsardi:/oauth/callback"

    /// The scheme ASWebAuthenticationSession watches for, without its colon.
    static let callbackScheme = "io.github.agbocsardi"
}

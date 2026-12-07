package app.waffle.android

// DevNetwork is a no-op in release builds. The debug variant installs a proxy
// and an extra CA for the local AT Protocol test network, and neither may exist
// in a build a user runs: the proxy becomes a trust root for DID resolution
// (spec/oauth.md §4). Keeping the two variants behind one name lets
// WaffleApplication call it without a build-type branch.
object DevNetwork {
    fun install() {}
}

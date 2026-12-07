import Foundation
import Testing
import WaffleCore

/// The gomobile facade is reachable from Swift and reports what the Go core
/// computes, which is the only thing the app should ask it for.
@Test func coreVersionIsBundled() {
    #expect(MobileVersion() == "0.1.0")
}

@Test func coreComputesTheRawCID() throws {
    var error: NSError?
    let cid = MobileCIDForRaw(Data("waffle".utf8), &error)
    #expect(error == nil)
    #expect(cid == "bafkreic7vnpuhufs7f2snz62vsy6il75c6hcaz6ftiadnugzqsr35quj7m")
}

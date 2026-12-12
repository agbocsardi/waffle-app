import Foundation
import Testing
@testable import Waffle

@Test func simultaneousThumbnailRequestsShareFrames() async throws {
    let clips = ["anna", "leo", "mia", "mum"].map { MediaClip.demoClip(named: $0) }
    let cache = ThumbnailCache.shared
    try await withThrowingTaskGroup(of: Void.self) { group in
        for url in clips + clips {
            group.addTask {
                let frame = await cache.frame(at: url)
                let image = try #require(frame)
                #expect(cache.cached(url) === image)
                #expect(image.size.width <= 540)
                #expect(image.size.height <= 960)
            }
        }
        try await group.waitForAll()
    }
}

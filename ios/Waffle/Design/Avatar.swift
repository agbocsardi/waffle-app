import SwiftUI

/// A person's avatar: their photo when the profile has one, otherwise the
/// initial on a per-person colour (`design/ui-build.md`, "Look").
struct Avatar: View {
    let name: String
    let colorHex: UInt32
    var photoData: Data?
    var size: CGFloat = 40

    var body: some View {
        Group {
            if let photoData, let image = UIImage(data: photoData) {
                Image(uiImage: image)
                    .resizable()
                    .scaledToFill()
            } else {
                Text(initial)
                    .font(.system(size: size * 0.36, weight: .semibold))
                    .foregroundStyle(.white)
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
                    .background(Color(hex: colorHex))
            }
        }
        .frame(width: size, height: size)
        .clipShape(.circle)
        // Decorative: the name is always written next to it.
        .accessibilityHidden(true)
    }

    private var initial: String {
        name.first.map { String($0).uppercased() } ?? "?"
    }
}

extension Avatar {
    init(person: Person, photoData: Data? = nil, size: CGFloat = 40) {
        self.init(name: person.name, colorHex: person.colorHex, photoData: photoData, size: size)
    }
}

/// Overlapping avatars for a group: the first two members, like the sketch
/// (`.stack`): the back one top-left, the front one smaller, at the bottom-right
/// and ringed in the background colour, so both initials read.
struct StackedAvatars: View {
    let members: [Person]
    var size: CGFloat = 40

    var body: some View {
        let small = size * 0.62
        ZStack(alignment: .topLeading) {
            if let first = members.first {
                Avatar(person: first, size: small)
            }
            if members.count > 1 {
                Avatar(person: members[1], size: small)
                    .padding(2)
                    .background(Theme.paper, in: .circle)
                    .offset(x: size - small - 2, y: size - small - 2)
            }
        }
        .frame(width: size, height: size, alignment: .topLeading)
        .accessibilityHidden(true)
    }
}

/// The avatar of a conversation: the peer, or a stack for a group.
struct ConversationAvatar: View {
    let conversation: Conversation
    var size: CGFloat = 40

    var body: some View {
        switch conversation.kind {
        case .direct:
            if let peer = conversation.members.first {
                Avatar(person: peer, size: size)
            } else {
                Avatar(name: conversation.title, colorHex: 0xCFC8BD, size: size)
            }
        case .group:
            StackedAvatars(members: conversation.members, size: size)
        }
    }
}

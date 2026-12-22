import Foundation

/// A cart of items.
@MainActor
public final class Cart: Priced {
    /// The items.
    private(set) var items: [Item] = []
    static let shared = Cart()
    var state: State = .empty

    public init() {}

    /// Adds an item.
    public func add(_ item: Item, count: Int = 1) {
        items.append(item)
        recompute()
        state = State.full(count)
        // NOTE: totals are cached until the next add.
        log(item.name)
    }

    func recompute() {
        let total = items.reduce(0) { $0 + $1.price }
        cached = total
    }

    var cached = 0

    public var price: Int { cached }

    enum State {
        case empty, full(Int)

        var isEmpty: Bool { self == .empty || label() }
        func label() -> Bool { shared.cached > 0 }
    }
}

private func log(_ s: String) { print(s) }

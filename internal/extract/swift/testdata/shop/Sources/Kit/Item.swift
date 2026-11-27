/// Something to buy.
public struct Item: Equatable, Priced {
    public let name: String
    public let price: Int
}

/// Has a price.
public protocol Priced {
    var price: Int { get }
    func discounted(by percent: Int) -> Int
}

public protocol Discountable: Priced {}

extension Priced {
    public func discounted(by percent: Int) -> Int { price * (100 - percent) / 100 }
}

fileprivate func helper() -> Int { 1 }

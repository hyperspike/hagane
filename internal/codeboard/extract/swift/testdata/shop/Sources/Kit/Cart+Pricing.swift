import Foundation
import Util

extension Cart: CustomStringConvertible, Discountable {
    public var description: String { format(cached) }
    var count: Int { items.count }

    func checkout() -> Int {
        let p = discounted(by: 10)
        Cart.shared.add(Item(name: "x", price: helper()))
        return p
    }
}

func helper() -> Int { 2 }

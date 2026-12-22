import XCTest
@testable import ShopKit

final class CartTests: XCTestCase {
    func testAdd() {
        let cart = Cart()
        cart.add(Item(name: "a", price: 1))
        XCTAssertEqual(cart.items.count, 1)
    }
}

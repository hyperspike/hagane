import XCTest
import Testing
@testable import Shop

final class CartTests: XCTestCase {
    override func setUp() {}
    func testAdd() { Cart().add(1) }
    func helper() {}
}

@Suite struct TotalTests {
    @Test func zero() {}
}

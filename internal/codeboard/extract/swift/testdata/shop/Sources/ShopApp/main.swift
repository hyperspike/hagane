import ShopKit
import struct ShopKit.Item

let cart = Cart.shared
cart.add(Item(name: "tea", price: 3))
print(ShopKit.Cart.shared)
let url = ProcessInfo.processInfo.environment["SHOP_URL"]
setenv("SHOP_MODE", "cli", 1)

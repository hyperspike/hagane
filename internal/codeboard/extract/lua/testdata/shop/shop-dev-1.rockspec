package = "shop"
version = "dev-1"
source = { url = "git://example.invalid/shop.git" }
dependencies = { "lua >= 5.1" }
build = {
  type = "builtin",
  modules = {
    ["shop"] = "src/shop/init.lua",
    ["shop.cart"] = "src/shop/cart.lua",
    ["shop.pricing"] = "src/shop/pricing.lua",
    ["shop.native"] = { "csrc/native.c" },
  },
}

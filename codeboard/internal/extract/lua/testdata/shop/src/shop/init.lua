--- The shop library.
-- Carts and pricing.
-- @module shop

local cart = require("shop.cart")
local pricing = require "shop.pricing"

local M = {}

--- The library's version.
M.VERSION = "1.0"

--- Starts an empty cart.
-- @return Cart
function M.new_cart()
  return cart.new()
end

function M.quote(n)
  return pricing.quote(n)
end

return M

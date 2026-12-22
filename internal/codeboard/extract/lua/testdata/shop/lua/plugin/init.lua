local util = require("plugin.util")

local M = {}

M.config = {
  on_open = function()
    util.log("open")
  end,
}

function M.setup(opts)
  local picker = util.Picker:new(opts)
  picker:find()
  vim.env.PLUGIN_ACTIVE = "1"
end

return M

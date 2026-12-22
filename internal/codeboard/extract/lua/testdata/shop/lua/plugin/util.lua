local M = {}

M.Picker = {}
M.Picker.__index = M.Picker

function M.Picker:new(opts)
  local obj = setmetatable({ opts = opts }, self)
  return obj
end

function M.Picker:find()
  M.log("find")
end

function M.log(msg)
  print(msg)
end

return M

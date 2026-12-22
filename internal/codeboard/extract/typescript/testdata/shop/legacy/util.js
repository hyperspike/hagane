const { format } = require("../src/lib/money");
const path = require("path");

function helper(c) {
  return format(c) + path.sep;
}

module.exports = { helper };

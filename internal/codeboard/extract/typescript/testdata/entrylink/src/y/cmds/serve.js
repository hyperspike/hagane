const { serve } = require('../../handlers');

exports.command = 'serve [port]';
exports.describe = 'Serve';
exports.handler = function (argv) {
  serve();
};

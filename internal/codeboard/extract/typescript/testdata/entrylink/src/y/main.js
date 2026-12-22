const yargs = require('yargs');
const remote = require('./cmds/remote');

yargs
  .scriptName('ytool')
  .command(require('./cmds/serve'))
  .command(remote)
  .commandDir('cmds')
  .parse();

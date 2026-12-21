module.exports = {
  command: 'remote <cmd>',
  describe: 'Remotes',
  builder: (y) => y.commandDir('remote_cmds'),
};

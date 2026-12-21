import yargs from 'yargs';
import { hideBin } from 'yargs/helpers';
import { serve, migrate } from './handlers';

const remote = {
  command: 'remote <url>',
  describe: 'Talk to a remote',
  handler: serve,
};

yargs(hideBin(process.argv))
  .scriptName('tool')
  .command('serve [port]', 'start the server', (y) => y.positional('port', {}), serve)
  .command('db', 'database', (y) =>
    y.command('migrate', 'run migrations', {}, migrate))
  .command(remote)
  .parse();

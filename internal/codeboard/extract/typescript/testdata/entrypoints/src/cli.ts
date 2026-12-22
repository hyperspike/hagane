import { Command, program } from 'commander';
import { serve, migrate } from './handlers';

program.name('shop').description('Shop admin');

program
  .command('serve <port>')
  .description('Start the server')
  .action(serve);

const db = program.command('db').description('Database tools');
db.command('migrate').action(migrate);
db.command('seed').action(() => migrate());

program.command('install [name]', 'install packages');

const report = new Command('report');
report.action(serve);
program.addCommand(report);

program.parse();

program.command('user').command('add').action(serve);

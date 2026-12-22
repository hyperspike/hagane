import yargs from 'yargs';
import path from 'path';
import * as status from './status';
import info from './info';

yargs()
  .scriptName('yt')
  .command(status)
  .command(info)
  .commandDir(path.join(__dirname, 'more'), { recurse: true })
  .parse();

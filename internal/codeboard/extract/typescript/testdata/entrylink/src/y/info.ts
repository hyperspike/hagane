import type { CommandModule } from 'yargs';
import { serve } from '../handlers';

const info: CommandModule = { command: 'info', describe: 'Info', handler: serve };
export default info;

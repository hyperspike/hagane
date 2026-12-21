import { Command } from 'commander';
import { serve } from '../handlers';

export const makeAdmin = () => new Command('admin').addCommand(new Command('reset').action(serve));

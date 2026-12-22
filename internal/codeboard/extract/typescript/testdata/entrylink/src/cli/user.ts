import { Command } from 'commander';
import { serve } from '../handlers';

export const userCommand = new Command('user').description('Users');
userCommand.command('add').action(serve);

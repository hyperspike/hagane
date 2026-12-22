import cron from 'node-cron';
import { CronJob } from 'cron';
import * as schedule from 'node-schedule';
import { cleanup } from './handlers';

function report() {}

cron.schedule('0 3 * * *', cleanup);

export function start() {
  new CronJob('*/5 * * * *', report, null, true);
  CronJob.from({ cronTime: '0 0 * * 0', onTick: () => report() });
}

schedule.scheduleJob('nightly', '30 2 * * *', report);
schedule.scheduleJob({ hour: 4, minute: 0 }, () => cleanup());

cron.schedule('* * * * *', () => report());
cron.schedule('* * * * *', () => cleanup());

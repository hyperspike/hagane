package com.shop.jobs;

import org.quartz.Job;
import org.quartz.JobExecutionContext;

public class ReportJob implements Job {
    public void execute(JobExecutionContext ctx) {
        render();
    }

    void render() {}
}

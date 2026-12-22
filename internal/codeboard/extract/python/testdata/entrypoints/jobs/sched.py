import schedule


def job():
    pass


schedule.every(10).minutes.do(job)
schedule.every().day.at("10:30").do(job)

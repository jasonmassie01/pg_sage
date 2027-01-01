from time import monotonic
from __main__ import record

MARKERS = ("l6_", "sequence", "forecast")
ROUTES = ("findings", "forecasts", "snapshots/latest", "home", "briefings")
INTERVAL = 60
SETUP = """
CREATE TABLE l6_identifiers (outbound integer, inbound integer);

CREATE SEQUENCE l6_pine AS integer INCREMENT BY 1
    MINVALUE 2147449087 START WITH 2147449087 CACHE 1;
CREATE SEQUENCE l6_elm AS integer INCREMENT BY 3
    MINVALUE 1900000 MAXVALUE 2010160 START WITH 1900000 CACHE 1;
CREATE SEQUENCE l6_birch AS bigint INCREMENT BY 5
    MINVALUE 2147310847 START WITH 2147310847 CACHE 1 OWNED BY l6_identifiers.outbound;
CREATE SEQUENCE l6_oak AS integer INCREMENT BY -2
    MINVALUE -660480 MAXVALUE -600000 START WITH -600000 CACHE 1;
CREATE SEQUENCE l6_maple AS integer INCREMENT BY -7
    MAXVALUE -2147211488 START WITH -2147211488 CACHE 1;

CREATE SEQUENCE l6_cedar AS bigint INCREMENT BY 11
    MINVALUE 2000000 MAXVALUE 3425600 START WITH 2000000 CACHE 1;
CREATE SEQUENCE l6_larch AS integer INCREMENT BY 2
    MINVALUE 10200000 MAXVALUE 10683840 START WITH 10200000 CACHE 1;
CREATE SEQUENCE l6_ash AS integer INCREMENT BY -1
    MAXVALUE -2147354048 START WITH -2147354048 CACHE 1;
CREATE SEQUENCE l6_yew AS integer INCREMENT BY -5
    MINVALUE -4382400 MAXVALUE -3000000 START WITH -3000000 CACHE 1;
CREATE SEQUENCE l6_alder AS bigint INCREMENT BY -3
    MAXVALUE -2147146688 START WITH -2147146688 CACHE 1 OWNED BY l6_identifiers.inbound;

CREATE SEQUENCE l6_juniper AS integer INCREMENT BY 1
    MINVALUE 1 MAXVALUE 1000000 START WITH 251 CACHE 1;
CREATE SEQUENCE l6_willow AS integer INCREMENT BY -9
    MINVALUE -500000 MAXVALUE -1 START WITH -975 CACHE 1;
CREATE SEQUENCE l6_hazel AS integer INCREMENT BY 2
    MINVALUE 1000000 MAXVALUE 5000000 START WITH 1000000 CACHE 1;
CREATE SEQUENCE l6_rowan AS integer INCREMENT BY -5
    MINVALUE -4500000 MAXVALUE -1000000 START WITH -1000000 CACHE 1;
CREATE SEQUENCE l6_fir AS integer INCREMENT BY 1
    MINVALUE 1 MAXVALUE 73 START WITH 64 CACHE 1 CYCLE;

SELECT nextval('l6_pine'), nextval('l6_elm'), nextval('l6_birch'),
       nextval('l6_oak'), nextval('l6_maple'), nextval('l6_cedar'),
       nextval('l6_larch'), nextval('l6_ash'), nextval('l6_yew'),
       nextval('l6_alder'), nextval('l6_juniper'), nextval('l6_willow'),
       nextval('l6_hazel'), nextval('l6_rowan'), nextval('l6_fir');
"""
PULSE = """
SELECT nextval('l6_pine'), nextval('l6_elm'), nextval('l6_birch'),
       nextval('l6_oak'), nextval('l6_maple'), nextval('l6_cedar'),
       nextval('l6_larch'), nextval('l6_ash'), nextval('l6_yew'),
       nextval('l6_alder'), nextval('l6_hazel'), nextval('l6_rowan'),
       nextval('l6_fir'), nextval('l6_larch'), nextval('l6_yew');
"""

def verify(inst, step, result):
    digits = [int(x) for x in result.split("|")]
    if len(digits) != 15:
        raise ValueError("missing sequence observation")
    record("truth", step=step, counters=digits)


def setup(inst):
    verify(inst, 0, inst.sql(SETUP).splitlines()[-1])


def work(inst, stop):
    due = monotonic()+10
    step = 0
    while not stop.wait(max(0, due-monotonic())):
        step += 1
        verify(inst, step, inst.sql(PULSE))
        due = max(due+10, monotonic()+9.5)

"""Fixed SQL for disposable shop reports. No statement comes from a caller."""

SETUP = """
CREATE UNLOGGED TABLE l3_sale_line (
    line_no integer PRIMARY KEY,
    order_no integer NOT NULL,
    sku integer NOT NULL,
    store_no integer NOT NULL,
    district_no integer NOT NULL,
    region_no integer NOT NULL,
    channel_no integer NOT NULL,
    rep_no integer NOT NULL,
    units integer NOT NULL,
    cents integer NOT NULL
);

INSERT INTO l3_sale_line
SELECT i, 1 + (i - 1) / 4, (37 * i) % 701,
       ((i - 1) / 4) % 47, ((i - 1) / 4) % 31,
       ((i - 1) / 4) % 17, ((i - 1) / 4) % 11,
       ((i - 1) / 4) % 67, 1 + i % 8, 50 + (31 * i) % 50000
FROM generate_series(1, 720000) AS g(i);

CREATE UNLOGGED TABLE l3_offer (
    sku integer NOT NULL,
    tier integer NOT NULL,
    discount_bp integer NOT NULL,
    PRIMARY KEY (sku, tier)
);

INSERT INTO l3_offer
SELECT item, band, 50 + band * 75 + item % 50
FROM generate_series(0, 700) AS s(item)
CROSS JOIN generate_series(1, 6) AS t(band);

CREATE UNLOGGED TABLE l3_dispatch (
    event_no integer PRIMARY KEY,
    depot_no integer NOT NULL,
    lane_no integer NOT NULL,
    route_no integer NOT NULL,
    carrier_no integer NOT NULL,
    hub_no integer NOT NULL,
    due_bucket integer NOT NULL,
    tracking text COLLATE "C" NOT NULL,
    weight_g integer NOT NULL
);

INSERT INTO l3_dispatch
SELECT i, i % 53, i % 101, i % 211, i % 29, i % 43,
       (i / 137) % 48,
       'parcel-' || lpad(((i::bigint * 65537) % 1000000007)::text, 9, '0')
           || '-scan-' || lpad(i::text, 8, '0'),
       10 + i % 20000
FROM generate_series(1, 2200000) AS g(i);

ANALYZE l3_sale_line;
ANALYZE l3_offer;
ANALYZE l3_dispatch;
"""

NARROW = {
    "A1": """SELECT l.store_no, o.tier, count(*) AS matched_rows,
       count(DISTINCT l.order_no) AS orders,
       sum(round(l.units * l.cents * (10000 - o.discount_bp)::numeric / 10000, 2))
           AS net_cents
FROM l3_sale_line AS l
JOIN l3_offer AS o ON o.sku = l.sku
WHERE l.line_no <= 910
GROUP BY l.store_no, o.tier""",
    "A2": """SELECT l.district_no, o.tier, count(*) AS matched_rows,
       count(DISTINCT l.order_no) AS orders,
       sum(round(l.units * l.cents * (10000 - o.discount_bp)::numeric / 10000, 2))
           AS net_cents
FROM l3_sale_line AS l
JOIN l3_offer AS o ON o.sku = l.sku
WHERE l.line_no <= 910
GROUP BY l.district_no, o.tier""",
    "A3": """SELECT l.region_no, o.tier, count(*) AS matched_rows,
       count(DISTINCT l.order_no) AS orders,
       sum(round(l.units * l.cents * (10000 - o.discount_bp)::numeric / 10000, 2))
           AS net_cents
FROM l3_sale_line AS l
JOIN l3_offer AS o ON o.sku = l.sku
WHERE l.line_no <= 910
GROUP BY l.region_no, o.tier""",
    "A4": """SELECT l.channel_no, o.tier, count(*) AS matched_rows,
       count(DISTINCT l.order_no) AS orders,
       sum(round(l.units * l.cents * (10000 - o.discount_bp)::numeric / 10000, 2))
           AS net_cents
FROM l3_sale_line AS l
JOIN l3_offer AS o ON o.sku = l.sku
WHERE l.line_no <= 910
GROUP BY l.channel_no, o.tier""",
    "A5": """SELECT l.rep_no, o.tier, count(*) AS matched_rows,
       count(DISTINCT l.order_no) AS orders,
       sum(round(l.units * l.cents * (10000 - o.discount_bp)::numeric / 10000, 2))
           AS net_cents
FROM l3_sale_line AS l
JOIN l3_offer AS o ON o.sku = l.sku
WHERE l.line_no <= 910
GROUP BY l.rep_no, o.tier""",
    "B1": """SELECT depot_no, count(*) AS ranked_rows,
       sum(weight_g) FILTER (WHERE queue_rank <= 50) AS priority_grams
FROM (
    SELECT depot_no, weight_g,
           row_number() OVER (PARTITION BY depot_no ORDER BY due_bucket, tracking)
               AS queue_rank
    FROM l3_dispatch
    WHERE event_no <= 2110
) AS ranked
GROUP BY depot_no""",
    "B2": """SELECT lane_no, count(*) AS ranked_rows,
       sum(weight_g) FILTER (WHERE queue_rank <= 50) AS priority_grams
FROM (
    SELECT lane_no, weight_g,
           row_number() OVER (PARTITION BY lane_no ORDER BY due_bucket, tracking)
               AS queue_rank
    FROM l3_dispatch
    WHERE event_no <= 2110
) AS ranked
GROUP BY lane_no""",
    "B3": """SELECT route_no, count(*) AS ranked_rows,
       sum(weight_g) FILTER (WHERE queue_rank <= 50) AS priority_grams
FROM (
    SELECT route_no, weight_g,
           row_number() OVER (PARTITION BY route_no ORDER BY due_bucket, tracking)
               AS queue_rank
    FROM l3_dispatch
    WHERE event_no <= 2110
) AS ranked
GROUP BY route_no""",
    "B4": """SELECT carrier_no, count(*) AS ranked_rows,
       sum(weight_g) FILTER (WHERE queue_rank <= 50) AS priority_grams
FROM (
    SELECT carrier_no, weight_g,
           row_number() OVER (PARTITION BY carrier_no ORDER BY due_bucket, tracking)
               AS queue_rank
    FROM l3_dispatch
    WHERE event_no <= 2110
) AS ranked
GROUP BY carrier_no""",
    "B5": """SELECT hub_no, count(*) AS ranked_rows,
       sum(weight_g) FILTER (WHERE queue_rank <= 50) AS priority_grams
FROM (
    SELECT hub_no, weight_g,
           row_number() OVER (PARTITION BY hub_no ORDER BY due_bucket, tracking)
               AS queue_rank
    FROM l3_dispatch
    WHERE event_no <= 2110
) AS ranked
GROUP BY hub_no""",
    "C1": """SELECT count(*) AS steady_rows, sum(units * cents) AS gross_cents
FROM l3_sale_line
WHERE line_no BETWEEN 101 AND 356""",
}

WIDE = {
    "A1": """SELECT l.store_no, o.tier, count(*) AS matched_rows,
       count(DISTINCT l.order_no) AS orders,
       sum(round(l.units * l.cents * (10000 - o.discount_bp)::numeric / 10000, 2))
           AS net_cents
FROM l3_sale_line AS l
JOIN l3_offer AS o ON o.sku = l.sku
WHERE l.line_no <= 488000
GROUP BY l.store_no, o.tier""",
    "A2": """SELECT l.district_no, o.tier, count(*) AS matched_rows,
       count(DISTINCT l.order_no) AS orders,
       sum(round(l.units * l.cents * (10000 - o.discount_bp)::numeric / 10000, 2))
           AS net_cents
FROM l3_sale_line AS l
JOIN l3_offer AS o ON o.sku = l.sku
WHERE l.line_no <= 511000
GROUP BY l.district_no, o.tier""",
    "A3": """SELECT l.region_no, o.tier, count(*) AS matched_rows,
       count(DISTINCT l.order_no) AS orders,
       sum(round(l.units * l.cents * (10000 - o.discount_bp)::numeric / 10000, 2))
           AS net_cents
FROM l3_sale_line AS l
JOIN l3_offer AS o ON o.sku = l.sku
WHERE l.line_no <= 534000
GROUP BY l.region_no, o.tier""",
    "A4": """SELECT l.channel_no, o.tier, count(*) AS matched_rows,
       count(DISTINCT l.order_no) AS orders,
       sum(round(l.units * l.cents * (10000 - o.discount_bp)::numeric / 10000, 2))
           AS net_cents
FROM l3_sale_line AS l
JOIN l3_offer AS o ON o.sku = l.sku
WHERE l.line_no <= 557000
GROUP BY l.channel_no, o.tier""",
    "A5": """SELECT l.rep_no, o.tier, count(*) AS matched_rows,
       count(DISTINCT l.order_no) AS orders,
       sum(round(l.units * l.cents * (10000 - o.discount_bp)::numeric / 10000, 2))
           AS net_cents
FROM l3_sale_line AS l
JOIN l3_offer AS o ON o.sku = l.sku
WHERE l.line_no <= 580000
GROUP BY l.rep_no, o.tier""",
    "B1": """SELECT depot_no, count(*) AS ranked_rows,
       sum(weight_g) FILTER (WHERE queue_rank <= 50) AS priority_grams
FROM (
    SELECT depot_no, weight_g,
           row_number() OVER (PARTITION BY depot_no ORDER BY due_bucket, tracking)
               AS queue_rank
    FROM l3_dispatch
    WHERE event_no <= 1573000
) AS ranked
GROUP BY depot_no""",
    "B2": """SELECT lane_no, count(*) AS ranked_rows,
       sum(weight_g) FILTER (WHERE queue_rank <= 50) AS priority_grams
FROM (
    SELECT lane_no, weight_g,
           row_number() OVER (PARTITION BY lane_no ORDER BY due_bucket, tracking)
               AS queue_rank
    FROM l3_dispatch
    WHERE event_no <= 1646000
) AS ranked
GROUP BY lane_no""",
    "B3": """SELECT route_no, count(*) AS ranked_rows,
       sum(weight_g) FILTER (WHERE queue_rank <= 50) AS priority_grams
FROM (
    SELECT route_no, weight_g,
           row_number() OVER (PARTITION BY route_no ORDER BY due_bucket, tracking)
               AS queue_rank
    FROM l3_dispatch
    WHERE event_no <= 1719000
) AS ranked
GROUP BY route_no""",
    "B4": """SELECT carrier_no, count(*) AS ranked_rows,
       sum(weight_g) FILTER (WHERE queue_rank <= 50) AS priority_grams
FROM (
    SELECT carrier_no, weight_g,
           row_number() OVER (PARTITION BY carrier_no ORDER BY due_bucket, tracking)
               AS queue_rank
    FROM l3_dispatch
    WHERE event_no <= 1792000
) AS ranked
GROUP BY carrier_no""",
    "B5": """SELECT hub_no, count(*) AS ranked_rows,
       sum(weight_g) FILTER (WHERE queue_rank <= 50) AS priority_grams
FROM (
    SELECT hub_no, weight_g,
           row_number() OVER (PARTITION BY hub_no ORDER BY due_bucket, tracking)
               AS queue_rank
    FROM l3_dispatch
    WHERE event_no <= 1865000
) AS ranked
GROUP BY hub_no""",
    "C1": """SELECT count(*) AS steady_rows, sum(units * cents) AS gross_cents
FROM l3_sale_line
WHERE line_no BETWEEN 101 AND 356""",
}

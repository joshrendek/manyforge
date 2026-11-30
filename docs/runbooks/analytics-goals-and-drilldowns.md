# Analytics goals and drill-downs

In a site's dashboard, open **Conversions** and expand **Manage goals and funnel**. A goal
matches a custom event such as `signup_created` or a browser pageview of an exact path such as
`/pricing`. Configure an ordered funnel by selecting two active goals. Archive a goal to stop
collecting new conversions for it. Renaming a goal keeps its measurement history.

An eligible visit starts at the first collected human browser pageview of a UTC day, after
the goal or funnel was enabled and before its archival. A visit converts once per goal.
Event hits include repeats. For the funnel, the second event must occur after the first step
on the same visit. The step-to-step rate uses visits completing step one as its denominator.
Today’s counts can change as the worker catches up. A previous-period comparison appears
when the earlier range was fully measured.

The entry country, channel and landing page filters combine with AND and are saved in the URL.
They scope the traffic summary, acquisition, conversion reports and Page by country. Country
comes from the entry pageview, including for pages viewed later. The page-country table shows
up to 20 pairs. Pageview share uses all pairs in the selection as its denominator. Choose
`unknown` to see browser visits without an accepted country.

## Verify a release

- Check migration 160, the `analytics_segments` rollup watermark and dashboard freshness. The
  worker catches up by one retained UTC day per historical sweep and then advances along live
  ingest. This rollup reports current/prior coverage independently of the original unfiltered
  traffic summary.
- On a test site, create a signup goal and a second goal. Start fresh browser visits after
  activation. Send the two events in order on one visit and in reverse order on another.
  Verify both first steps and one ordered conversion. Apply a known landing/channel filter and
  compare the same eligible visits across the reports.
- For server forwarding, check the original browser context and the UTC day first.
  See [Browser event forwarding](analytics-browser-forwarding.md).

The segment rollup stores daily aggregate cells for observed entry country, channel and landing
path combinations. Every visitor-day belongs to exactly one of those cells. Distinct counts
can be summed across cells for a single day and a single reported value. Site totals use a
separate metric so summing visitors across several viewed pages is unnecessary. The raw
identity is used only inside the worker. Production read queries use scoped aggregate tables
and the shared 90-day retention window.

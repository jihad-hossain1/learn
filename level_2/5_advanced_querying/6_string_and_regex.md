# Lesson 5.6: Strings & Regular Expressions

> **Level:** Intermediate · **Time:** about 90 minutes · **Needs:** Lessons 2.4 (`LIKE`), 3.3 (`CHECK` constraints), 5.1 (CTEs), 5.4 (`CASE`, `NULLIF`)

## What you'll learn

1. Finding what you **can't see**: extra spaces, and a "space" from Excel that `btrim` doesn't remove
2. The **string functions** you'll use every week, and three with surprises: `||` with `NULL`, `lpad`, `initcap`
3. **Regular expressions**: the syntax on one page, `~`, and where PostgreSQL differs from JavaScript (`\b` isn't a word boundary)
4. The **regex functions**: replace, extract, count, split, and why `regexp_matches` makes rows disappear
5. **Cleaning phone numbers**: twelve hand-written contacts into one format, and a list of those that need a person
6. **Pulling SKUs and order numbers** out of customer messages
7. Checking text **before a cast**, so that one bad value doesn't stop an import
8. User input inside a pattern, and what regular expressions cost: 109 ms against 12 ms for `LIKE`

> 🔄 **Reset first:** `./seeds/reset.sh`. This lesson has no migration. It creates two practice tables and drops them at the end.

> 🧪 All outputs come from PostgreSQL 18.7, in a database with the locale `en_US.utf8`. Some functions were added in PostgreSQL 14 to 16; that's noted where they appear.

---

## 0. Setup

```sql
CREATE TABLE import_contacts (
    id    int PRIMARY KEY,
    name  text,
    phone text,
    email text
);
INSERT INTO import_contacts VALUES
  ( 1, ' Nadia Islam ',       '01811-000003',                'Nadia@Mail.com '),
  ( 2, 'rashid KHAN',         '+880 1712 345678',            'rashid.khan@mail.com'),
  ( 3, 'Shirin  Akter',       '8801912345678',               'shirin@mail.com'),
  ( 4, 'Jamal Hossain',       '(017) 1398-7654',             'jamal@mail'),
  ( 5, 'Ayesha Siddika',      '০১৮১২-৩৪৫৬৭৮',                 'ayesha@mail.com'),
  ( 6, E'Tareq Aziz\u00a0',   E'01612345678\u00a0',          E'tareq@mail.com\u00a0'),
  ( 7, 'Lamia Haque',         '02-9876543',                  'lamia@mail.com'),
  ( 8, 'Rashid Khan',         '01712345678',                 'rashid.khan@mail.com'),
  ( 9, 'Sumon Das',           '01512 345 678 / 01812345678', 'sumon@mail.com'),
  (10, 'Mou',                 'n/a',                         'mou@mail.com'),
  (11, 'Karim Ahmed',         '+8801911222333',              'karim@mail.com'),
  (12, 'Robert O''Neil',      '+1 (212) 555-0147',           'rob@mail.com');

CREATE TABLE support_messages (
    id   int PRIMARY KEY,
    body text NOT NULL
);
INSERT INTO support_messages VALUES
  (1, 'Order 4: the KIT-MUG-350 arrived broken :('),
  (2, 'do you still have kit-jar-gls or KIT-KETL-STL?'),
  (3, 'I want to return LGT-STR-LED,TEX-CUS-CTN from order #7'),
  (4, 'Where is my order?? It has been 12 days'),
  (5, 'Is the KIT-MUG-500 coming? Call me: 01711-000001'),
  (6, 'Order#11 / order 12: wrong e-mail address, please use fatema.k@mail.com');
```

(`E'…\u00a0'` is a string with an escape: `\u00a0` is the character with that Unicode number. Section 2 explains it.)

---

## 1. The ShopNest problem

ShopNest had a stall at a craft fair. Visitors wrote their names and phone numbers on a sheet, someone typed it into Excel, and now it should go into `customers`:

```sql
SELECT id, name, phone, email FROM import_contacts ORDER BY id;
```

```
 id |      name      |            phone            |        email
----+----------------+-----------------------------+----------------------
  1 |  Nadia Islam   | 01811-000003                | Nadia@Mail.com
  2 | rashid KHAN    | +880 1712 345678            | rashid.khan@mail.com
  3 | Shirin  Akter  | 8801912345678               | shirin@mail.com
  4 | Jamal Hossain  | (017) 1398-7654             | jamal@mail
  5 | Ayesha Siddika | ০১৮১২-৩৪৫৬৭৮                | ayesha@mail.com
  6 | Tareq Aziz     | 01612345678                 | tareq@mail.com
  7 | Lamia Haque    | 02-9876543                  | lamia@mail.com
  8 | Rashid Khan    | 01712345678                 | rashid.khan@mail.com
  9 | Sumon Das      | 01512 345 678 / 01812345678 | sumon@mail.com
 10 | Mou            | n/a                         | mou@mail.com
 11 | Karim Ahmed    | +8801911222333              | karim@mail.com
 12 | Robert O'Neil  | +1 (212) 555-0147           | rob@mail.com
```

Every person wrote their number in their own way. The table accepts just one, the international format E.164 (Lesson 3.3):

```sql
SELECT count(*)                                            AS contacts,
       count(*) FILTER (WHERE phone ~ '^\+[1-9][0-9]{7,14}$') AS accepted
FROM   import_contacts;
```

```
 contacts | accepted
----------+----------
       12 |        1
```

One of twelve. And support has a second wish: a list of the products and orders that customers mention in their messages. Both are the same kind of work: finding and changing **patterns in text**.

---

## 2. First, look at what's really there

Contact 6 looks fine in the output above. But:

```sql
SELECT id, email, length(email) AS length, email LIKE '%.com' AS ends_with_com
FROM   import_contacts
WHERE  id IN (1, 5, 6);
```

```
 id |      email      | length | ends_with_com
----+-----------------+--------+---------------
  1 | Nadia@Mail.com  |     15 | f
  5 | ayesha@mail.com |     15 | t
  6 | tareq@mail.com  |     15 | f
```

`Nadia@Mail.com` and `tareq@mail.com` have 14 characters, but PostgreSQL counts 15. Both end with something invisible. For contact 1, it's a space, and `btrim` removes it. Watch contact 6:

```sql
SELECT id,
       length(btrim(email))                          AS btrim,
       length(regexp_replace(email, '\s+$', ''))     AS regex_space,
       right(email, 1) = ' '                         AS is_space,
       ascii(right(email, 1))                        AS code
FROM   import_contacts
WHERE  id IN (1, 6);
```

```
 id | btrim | regex_space | is_space | code
----+-------+-------------+----------+------
  1 |    14 |          14 | t        |   32
  6 |    15 |          15 | f        |  160
```

Its last character has the code 160, not 32. That's a **non-breaking space** (`U+00A0`). Excel, Word and web pages use it, it looks exactly like a space, and **neither `btrim` nor the regex class `\s` treats it as one**. A login with this email would fail, and nobody could see why.

So turn it into a normal space first, then trim:

```sql
SELECT id, length(btrim(replace(email, E'\u00a0', ' '))) AS length
FROM   import_contacts
WHERE  id IN (1, 6);
```

```
 id | length
----+--------
  1 |     14
  6 |     14
```

`btrim(text)` removes only spaces, not tabs or line breaks. Give it a list of characters for that: `btrim(name, E' \t\r\n')`. `ltrim` and `rtrim` work on one side.

> 💡 When two values look equal and aren't, compare `length()`, then look at `ascii()` of the suspicious character, or at everything with `convert_to(value, 'UTF8')`.

---

## 3. The string toolbox

### 3.1 Joining

```sql
SELECT 'Nadia' || ' ' || NULL                      AS with_operator,
       concat('Nadia', ' ', NULL)                  AS with_concat,
       concat_ws(', ', 'Dhaka', NULL, 'Bangladesh') AS with_separator,
       format('%s has %s orders', 'Nadia', 3)      AS with_format;
```

```
 with_operator | with_concat |  with_separator   |    with_format
---------------+-------------+-------------------+--------------------
               | Nadia       | Dhaka, Bangladesh | Nadia has 3 orders
```

**`||` with `NULL` gives `NULL`**, so one missing part deletes the whole text. `concat` skips `NULL`. `concat_ws` ("with separator") does as well, and doesn't leave an empty place between commas. It's the right one for addresses. (It doesn't skip empty strings. Use `nullif(city, '')` for those.)

### 3.2 Cutting

```sql
SELECT left('KIT-MUG-350', 3)               AS first_3,
       right('KIT-MUG-350', 3)              AS last_3,
       left('KIT-MUG-350', -4)              AS without_last_4,
       substring('KIT-MUG-350' FROM 5 FOR 3) AS from_5,
       split_part('KIT-MUG-350', '-', 2)    AS part_2,
       split_part('KIT-MUG-350', '-', -1)   AS last_part,
       position('-' IN 'KIT-MUG-350')       AS first_dash;
```

```
 first_3 | last_3 | without_last_4 | from_5 | part_2 | last_part | first_dash
---------+--------+----------------+--------+--------+-----------+------------
 KIT     | 350    | KIT-MUG        | MUG    | MUG    | 350       |          4
```

`split_part` with a negative number counts from the end (PostgreSQL 14+). If there's no such part, it returns an empty string, not `NULL`. `position` returns 0 if there's nothing to find.

For ShopNest, the first part of the SKU is the product group:

```sql
SELECT split_part(sku, '-', 1) AS prefix, count(*) AS products
FROM   products
GROUP  BY 1
ORDER  BY 2 DESC;
```

```
 prefix | products
--------+----------
 KIT    |        6
 DEC    |        5
 LGT    |        4
 TEX    |        3
```

### 3.3 Changing

```sql
SELECT replace('45,00 Tk', ',', '.')         AS replace,
       translate('(017) 1398-7654', '() -', '') AS translate,
       lpad('42', 6, '0')                    AS invoice_no,
       lpad('1234567', 6, '0')               AS too_long,
       upper('kit-mug') AS upper, lower('Nadia@Mail.com') AS lower;
```

```
 replace  |  translate  | invoice_no | too_long |  upper  |     lower
----------+-------------+------------+----------+---------+----------------
 45.00 Tk | 01713987654 | 000042     | 123456   | KIT-MUG | nadia@mail.com
```

- `replace` exchanges a whole piece of text. `translate` works **character by character**: each one in the second argument becomes the one at the same place in the third. If there isn't one, it's removed.
- **`lpad` also cuts.** `1234567` became `123456`, a different invoice number, without any warning. Choose a length that's really enough.

### 3.4 `initcap` doesn't know names

```sql
SELECT initcap('rashid KHAN') AS a, initcap('robert o''neil') AS b,
       initcap('ronald mcdonald') AS c, initcap('LED string lights') AS d;
```

```
      a      |       b       |        c        |         d
-------------+---------------+-----------------+-------------------
 Rashid Khan | Robert O'Neil | Ronald Mcdonald | Led String Lights
```

It makes the first letter of each word large and the rest small. "McDonald" and "LED" are wrong afterwards. Use it to repair names written entirely in capitals or small letters, and leave the others as people wrote them.

---

## 4. Regular expressions

`LIKE` knows two wildcards. A **regular expression** can say "three capital letters, a hyphen, then at least one digit". In PostgreSQL:

| Operator | Meaning |
|---|---|
| `text ~ 'pattern'` | matches |
| `text ~* 'pattern'` | matches, ignoring case |
| `text !~ 'pattern'`, `!~*` | doesn't match |

### 4.1 The syntax on one page

| Pattern | Matches |
|---|---|
| `abc` | exactly this text |
| `.` | any one character |
| `[abc]`, `[a-z]`, `[^0-9]` | one of these, one in the range, one that is **not** a digit |
| `\d` `\s` `\w` | a digit, a space (or tab, line break), a letter, digit or `_` |
| `\D` `\S` `\W` | the opposite |
| `a?` `a*` `a+` | 0 or 1, 0 or more, 1 or more |
| `a{3}` `a{2,4}` `a{2,}` | exactly 3, 2 to 4, at least 2 |
| `^` `$` | the start and the end of the text |
| `(…)` | a group that is remembered |
| `(?:…)` | a group that isn't |
| `a\|b` | a or b |
| `\m` `\M` `\y` | the start of a word, its end, either |
| `\.` `\+` `\(` | the character itself |

### 4.2 Reading ShopNest's own patterns

Now you can read the constraints of Lesson 3.3:

- **`^\+[1-9][0-9]{7,14}$`** (phone): start, a real plus sign, a digit from 1 to 9, 7 to 14 more digits, end.
- **`^[A-Z0-9]+(-[A-Z0-9]+)*$`** (SKU): start, capitals or digits, then any number of groups made of a hyphen and more capitals or digits, end.
- **`^[^@\s]+@[^@\s]+\.[^@\s]+$`** (email): something without `@` or spaces, `@`, something, a dot, something.

### 4.3 Without `^` and `$`, a part is enough

```sql
SELECT 'my number is 01711000001, ok?' ~  '01[3-9]\d{8}'  AS contains,
       'my number is 01711000001, ok?' ~ '^01[3-9]\d{8}$' AS is;
```

```
 contains | is
----------+----
 t        | f
```

To **find** something in a text, leave them out. To **check** a value, always use both. A constraint without them would accept any text that has a phone number in it somewhere.

### 4.4 ⚠️ `\b` and `\d`

```sql
SELECT 'the cat sat' ~ '\bcat\b'   AS b,
       'the cat sat' ~ '\ycat\y'   AS y,
       'the cat sat' ~ '\mcat\M'   AS m_and_m,
       '০১৭১১'       ~ '^\d+$'     AS bangla_digits;
```

```
 b | y | m_and_m | bangla_digits
---+---+---------+---------------
 f | t | t       | f
```

- **`\b` isn't a word boundary in PostgreSQL.** It means the backspace character, so the pattern copied from JavaScript is valid and never matches. Use **`\y`**, or `\m` and `\M`.
- **`\d` doesn't match Bangla digits** here. Worse, `\D` ("not a digit") does, so removing all `\D` deletes them. You'll need this in section 6. (Which characters count as digits and letters depends on the database's locale.)

### 4.5 Greedy or not

`*` and `+` take as much as they can. With a `?` behind them, they take as little as possible:

```sql
SELECT substring('<b>Mug</b> and <b>Jar</b>' FROM '<b>(.*)</b>')    AS greedy,
       substring('<b>Mug</b> and <b>Jar</b>' FROM '<b>(.*?)</b>')   AS non_greedy,
       substring('<b>Mug</b> and <b>Jar</b>' FROM '<b>([^<]*)</b>') AS precise;
```

```
       greedy       | non_greedy | precise
--------------------+------------+---------
 Mug</b> and <b>Jar | Mug        | Mug
```

But PostgreSQL decides this **for the whole pattern**, not for each quantifier. The first one sets the direction:

```sql
SELECT substring('Total: 1234 Tk' FROM '^.*?(\d+)')     AS surprising,
       substring('Total: 1234 Tk' FROM '^\D*(\d+)')     AS better;
```

```
 surprising | better
------------+--------
 1          | 1234
```

In JavaScript, the first pattern returns `1234`. Here, `.*?` makes the whole expression non-greedy, and `\d+` is content with a single digit. So say what you mean, "everything that isn't a digit", instead of "anything, but not too much".

---

## 5. The regex functions

### 5.1 `regexp_replace`

```sql
SELECT regexp_replace('017-13 98', '\D', '')                        AS first_only,
       regexp_replace('017-13 98', '\D', '', 'g')                   AS all_of_them,
       regexp_replace('Uddin, Rahim', '^(\w+), (\w+)$', '\2 \1')    AS swapped;
```

```
 first_only | all_of_them |   swapped
------------+-------------+-------------
 01713 98   | 0171398     | Rahim Uddin
```

**Without the flag `'g'` (global), it replaces only the first match.** `\1` and `\2` insert what the groups matched. The other common flag is `'i'`, for ignoring case.

### 5.2 Extracting

```sql
SELECT substring('KIT-MUG-350' FROM '\d+$')                           AS digits,
       regexp_match('KIT-MUG-350', '^([A-Z]+)-([A-Z]+)-(\w+)$')       AS all_groups,
       (regexp_match('KIT-MUG-350', '^([A-Z]+)-([A-Z]+)-(\w+)$'))[2]  AS group_2,
       regexp_count('KIT-MUG-350', '-')                               AS dashes;
```

```
 digits |  all_groups   | group_2 | dashes
--------+---------------+---------+--------
 350    | {KIT,MUG,350} | MUG     |      2
```

- **`substring(text FROM pattern)`** returns the first match, or the first group if there is one. It's the shortest way to get one value.
- **`regexp_match`** returns all groups of the first match as an array. Note the parentheses around the call before `[2]`.
- **`regexp_count`** counts. It's one of the functions that came with PostgreSQL 15, like `regexp_substr`, `regexp_like` and `regexp_instr`, which you may know from Oracle.

When nothing matches, `substring` and `regexp_match` return `NULL`, and `regexp_count` returns 0.

### 5.3 ⚠️ `regexp_matches` makes rows disappear

With an "es" at the end, the function returns **a row for each match**:

```sql
SELECT id, regexp_matches(body, 'order\s*#?\s*(\d+)', 'gi') AS order_no
FROM   support_messages;
```

```
 id | order_no
----+----------
  1 | {4}
  3 | {7}
  6 | {11}
  6 | {12}
```

Message 6 appears twice, for its two orders. That's what `'g'` is for. But messages 2, 4 and 5 are **gone**: no match, no row. In a report about all messages, that's a bug that nobody notices. Use `regexp_match` for at most one result per row, or a `LEFT JOIN LATERAL` (Lesson 4.4) to keep every message:

```sql
SELECT m.id, o.match[1] AS order_no
FROM   support_messages m
LEFT   JOIN LATERAL regexp_matches(m.body, 'order\s*#?\s*(\d+)', 'gi') AS o(match) ON true
ORDER  BY m.id;
```

```
 id | order_no
----+----------
  1 | 4
  2 |
  3 | 7
  4 |
  5 |
  6 | 11
  6 | 12
```

### 5.4 Splitting

```sql
SELECT string_to_array('eco,gift,handmade', ',')                    AS simple,
       regexp_split_to_array('eco;  gift ,handmade', '\s*[;,]\s*')  AS with_pattern;

SELECT * FROM string_to_table('eco,gift,handmade', ',') WITH ORDINALITY AS t(tag, position);
```

```
       simple        |    with_pattern
---------------------+---------------------
 {eco,gift,handmade} | {eco,gift,handmade}

   tag    | position
----------+----------
 eco      |        1
 gift     |        2
 handmade |        3
```

`string_to_table` (PostgreSQL 14+) and `regexp_split_to_table` return rows. `WITH ORDINALITY` adds their number. The way back is `string_agg` (Lesson 2.6).

---

## 6. Cleaning the phone numbers

Bangladeshi mobile numbers have ten digits after the country code: `1`, a digit from 3 to 9 for the operator, and eight more. People write them as `01…`, `8801…` or `+8801…`. The target is `+8801XXXXXXXXX`.

### 6.1 First attempt

Remove everything that isn't a digit, and look at what's left:

```sql
SELECT id, phone, regexp_replace(phone, '\D', '', 'g') AS digits
FROM   import_contacts
ORDER  BY id;
```

```
 id |            phone            |         digits
----+-----------------------------+------------------------
  1 | 01811-000003                | 01811000003
  2 | +880 1712 345678            | 8801712345678
  3 | 8801912345678               | 8801912345678
  4 | (017) 1398-7654             | 01713987654
  5 | ০১৮১২-৩৪৫৬৭৮                |
  6 | 01612345678                 | 01612345678
  7 | 02-9876543                  | 029876543
  8 | 01712345678                 | 01712345678
  9 | 01512 345 678 / 01812345678 | 0151234567801812345678
 10 | n/a                         |
 11 | +8801911222333              | 8801911222333
 12 | +1 (212) 555-0147           | 12125550147
```

Most are usable now. But look at three of them:

- **Contact 5 is empty.** The Bangla digits aren't `\d`, so they were removed.
- **Contact 9 has 22 digits**: two numbers have become one.
- **Contact 12** has lost its `+`. `12125550147` might now be taken for something else.

### 6.2 Step by step

`translate` turns the Bangla digits into Western ones before anything is removed. Then a `CASE` accepts only what it recognizes for certain:

```sql
WITH step1 AS (
    SELECT id, name, phone,
           translate(phone, '০১২৩৪৫৬৭৮৯', '0123456789') AS western
    FROM   import_contacts
), step2 AS (
    SELECT *, regexp_replace(western, '\D', '', 'g') AS digits
    FROM   step1
)
SELECT id, phone,
       CASE
           WHEN digits ~ '^(880|0)1[3-9]\d{8}$'              THEN '+880' || right(digits, 10)
           WHEN western ~ '^\s*\+' AND digits !~ '^880'
                AND digits ~ '^[1-9]\d{7,14}$'               THEN '+' || digits
       END AS clean_phone
FROM   step2
ORDER  BY id;
```

```
 id |            phone            |  clean_phone
----+-----------------------------+----------------
  1 | 01811-000003                | +8801811000003
  2 | +880 1712 345678            | +8801712345678
  3 | 8801912345678               | +8801912345678
  4 | (017) 1398-7654             | +8801713987654
  5 | ০১৮১২-৩৪৫৬৭৮                | +8801812345678
  6 | 01612345678                 | +8801612345678
  7 | 02-9876543                  |
  8 | 01712345678                 | +8801712345678
  9 | 01512 345 678 / 01812345678 |
 10 | n/a                         |
 11 | +8801911222333              | +8801911222333
 12 | +1 (212) 555-0147           | +12125550147
```

Nine of twelve. Three stay `NULL`: a landline number, two numbers in one field, and "n/a".

**That's how it should be.** You could write a rule for "take the first of two numbers". But was the first one right? A pattern that recognizes 95 % and hands the rest to a person is better than one that guesses, because a wrong number looks exactly like a right one.

> 💡 Real applications that handle numbers from many countries use the library libphonenumber. The database's constraint still makes sure that nothing else gets in.

### 6.3 Names and emails, and into `customers`

Put it all together. The email is checked with the constraint's pattern, and the reasons for rejecting a contact are collected in a column:

```sql
CREATE TABLE clean_contacts AS
WITH prepared AS (
    SELECT id,
           btrim(regexp_replace(name, '[\s\u00a0]+', ' ', 'g'))             AS name,
           lower(btrim(replace(email, E'\u00a0', ' ')))                     AS email,
           phone                                                            AS raw_phone,
           translate(phone, '০১২৩৪৫৬৭৮৯', '0123456789')                      AS western
    FROM   import_contacts
), digits AS (
    SELECT *, regexp_replace(western, '\D', '', 'g') AS digits FROM prepared
), checked AS (
    SELECT id, email, raw_phone,
           CASE WHEN name IN (lower(name), upper(name)) OR name ~ '\m[a-z]+ [A-Z]{2,}\M'
                THEN initcap(name) ELSE name END AS full_name,
           CASE WHEN digits ~ '^(880|0)1[3-9]\d{8}$' THEN '+880' || right(digits, 10)
                WHEN western ~ '^\s*\+' AND digits !~ '^880'
                     AND digits ~ '^[1-9]\d{7,14}$'  THEN '+' || digits
           END AS phone
    FROM   digits
)
SELECT id, full_name, email, phone,
       nullif(concat_ws('; ',
           CASE WHEN email !~ '^[^@\s]+@[^@\s]+\.[^@\s]+$' THEN 'email: ' || email END,
           CASE WHEN phone IS NULL                         THEN 'phone: ' || raw_phone END), '') AS problems
FROM   checked;

SELECT * FROM clean_contacts ORDER BY id;
```

```
 id |   full_name    |        email         |     phone      |              problems
----+----------------+----------------------+----------------+------------------------------------
  1 | Nadia Islam    | nadia@mail.com       | +8801811000003 |
  2 | Rashid Khan    | rashid.khan@mail.com | +8801712345678 |
  3 | Shirin Akter   | shirin@mail.com      | +8801912345678 |
  4 | Jamal Hossain  | jamal@mail           | +8801713987654 | email: jamal@mail
  5 | Ayesha Siddika | ayesha@mail.com      | +8801812345678 |
  6 | Tareq Aziz     | tareq@mail.com       | +8801612345678 |
  7 | Lamia Haque    | lamia@mail.com       |                | phone: 02-9876543
  8 | Rashid Khan    | rashid.khan@mail.com | +8801712345678 |
  9 | Sumon Das      | sumon@mail.com       |                | phone: 01512 345 678 / 01812345678
 10 | Mou            | mou@mail.com         |                | phone: n/a
 11 | Karim Ahmed    | karim@mail.com       | +8801911222333 |
 12 | Robert O'Neil  | rob@mail.com         | +12125550147   |
```

(`[\s\u00a0]+` in the name: a regex understands `\u00a0` too, so one step handles normal and non-breaking spaces, and turns several into one.)

Contacts 2 and 8 are the same person now, which the raw data didn't show. And two are customers already. Import the rest, in a transaction so that you can undo it:

```sql
BEGIN;
INSERT INTO customers (email, full_name, phone)
SELECT DISTINCT ON (c.email) c.email, c.full_name, c.phone
FROM   clean_contacts c
WHERE  c.problems IS NULL
AND    NOT EXISTS (SELECT 1 FROM customers x WHERE lower(x.email) = c.email)
ORDER  BY c.email, c.id
RETURNING full_name, email, phone;
ROLLBACK;
```

```
   full_name    |        email         |     phone
----------------+----------------------+----------------
 Ayesha Siddika | ayesha@mail.com      | +8801812345678
 Rashid Khan    | rashid.khan@mail.com | +8801712345678
 Robert O'Neil  | rob@mail.com         | +12125550147
 Shirin Akter   | shirin@mail.com      | +8801912345678
 Tareq Aziz     | tareq@mail.com       | +8801612345678
```

Five new customers, and every one passed the constraints. The four contacts with problems go back to the person who typed them, with the reason. For Karim, who's a customer without a phone number, you'd need an `UPDATE`. Lesson 7.2 does both in one statement.

---

## 7. Pulling SKUs out of messages

A SKU is three letters, followed by one or two groups of a hyphen and letters or digits. In a message, it can be anywhere, more than once, and in small letters:

```sql
SELECT m.id, upper(s.match[1]) AS sku
FROM   support_messages m
CROSS  JOIN LATERAL regexp_matches(m.body, '\m([a-z]{3}(?:-[a-z0-9]+){1,2})\M', 'gi') AS s(match)
ORDER  BY m.id;
```

```
 id |     sku
----+--------------
  1 | KIT-MUG-350
  2 | KIT-JAR-GLS
  2 | KIT-KETL-STL
  3 | LGT-STR-LED
  3 | TEX-CUS-CTN
  5 | KIT-MUG-500
```

Reading the pattern: `\m` is the start of a word, `[a-z]{3}` three letters (with `'i'`, large or small), and `(?:-[a-z0-9]+){1,2}` one or two more groups. `\M` ends the word. The hyphen in "e-mail" doesn't fool it, since "e" isn't three letters, and neither does the phone number.

But a word like "eco-friendly" would. A pattern only knows what a SKU **looks like**. Whether it **exists** is something only the table knows, so join it:

```sql
SELECT m.id, upper(s.match[1]) AS mentioned, p.name, p.stock
FROM   support_messages m
CROSS  JOIN LATERAL regexp_matches(m.body, '\m([a-z]{3}(?:-[a-z0-9]+){1,2})\M', 'gi') AS s(match)
LEFT   JOIN products p ON p.sku = upper(s.match[1])
ORDER  BY m.id, mentioned;
```

```
 id |  mentioned   |         name         | stock
----+--------------+----------------------+-------
  1 | KIT-MUG-350  | Ceramic Mug          |   120
  2 | KIT-JAR-GLS  | Glass Storage Jar    |     0
  2 | KIT-KETL-STL | Steel Kettle         |    30
  3 | LGT-STR-LED  | LED String Lights    |    75
  3 | TEX-CUS-CTN  | Cotton Cushion Cover |    60
  5 | KIT-MUG-500  |                      |
```

`KIT-MUG-500` doesn't exist, and the `LEFT JOIN` shows it instead of hiding it. The support team gets a list with product names and stock.

---

## 8. Check before you cast

A supplier sends prices as text:

```sql
SELECT v::numeric FROM (VALUES ('12.50'), ('12.5O'), ('1,200'), ('TBD')) AS t(v);
```

```
ERROR:  invalid input syntax for type numeric: "12.5O"
```

There's a letter O in the second one. **One bad value stops the whole statement.** You could check with a regular expression. PostgreSQL 16 and later can also answer the question directly:

```sql
SELECT v,
       v ~ '^\d+(\.\d+)?$'            AS regex,
       pg_input_is_valid(v, 'numeric') AS input_is_valid,
       CASE WHEN v ~ '^\d+(\.\d+)?$' THEN v::numeric END AS price
FROM   (VALUES ('12.50'), ('12.5O'), ('1,200'), ('TBD'), ('-3'), ('NaN'), ('1e3')) AS t(v);
```

```
   v   | regex | input_is_valid | price
-------+-------+----------------+-------
 12.50 | t     | t              | 12.50
 12.5O | f     | f              |
 1,200 | f     | f              |
 TBD   | f     | f              |
 -3    | f     | t              |
 NaN   | f     | t              |
 1e3   | f     | t              |
```

They answer different questions. `pg_input_is_valid` says whether the **cast works**. The regular expression says whether it **looks like a price**. `-3` and `NaN` ("not a number") are valid `numeric` values, and terrible prices.

> ⚠️ Put the check and the cast into a **`CASE`**. In `WHERE v ~ '^\d+$' AND v::int > 10`, PostgreSQL may evaluate the conditions in a different order, and the cast fails after all.

---

## 9. User input inside a pattern

An admin page searches with `~`, and somebody looks for "C++":

```sql
SELECT 'C++ for beginners' ~ 'C++';
```

```
ERROR:  invalid regular expression: quantifier operand invalid
```

The user typed text, but PostgreSQL read a pattern. Other characters don't raise an error, they just match too much: `.` matches any character. If you want to find **text**, don't use a pattern at all:

```sql
SELECT position(lower('c++') IN lower('C++ for beginners')) > 0 AS contains,
       starts_with('KIT-MUG-350', 'KIT-')                       AS begins_with;
```

```
 contains | begins_with
----------+-------------
 t        | t
```

`LIKE` has the same problem with `%` and `_`. A search for `_` finds everything:

```sql
SELECT count(*) FILTER (WHERE name LIKE '%' || '_' || '%')   AS unescaped,
       count(*) FILTER (WHERE name LIKE '%' || '\_' || '%')  AS escaped
FROM   products;
```

```
 unescaped | escaped
-----------+---------
        18 |       0
```

If you need `LIKE` with user input, escape `\`, `%` and `_` in the application first. (That's separate from SQL injection: always pass the value as a parameter, Lesson 13.4.)

Never let users supply whole patterns. A complicated one can keep a CPU core busy for a very long time.

---

## 10. What it costs

A table with 200,000 contacts:

```sql
CREATE TABLE lab_contacts AS
SELECT g AS id,
       CASE g % 3 WHEN 0 THEN '+8801' || (300000000 + g * 7)
                  WHEN 1 THEN '01' || (300000000 + g * 7)
                  ELSE        '01' || left((300000000 + g * 7)::text, 3) || '-' || right((300000000 + g * 7)::text, 6)
       END AS phone,
       'user' || g || '@mail.com' AS email
FROM   generate_series(1, 200000) AS g;
VACUUM ANALYZE lab_contacts;
```

Finding the 2,000 emails that end with `99@mail.com`, without parallel workers:

| Condition | Time |
|---|---:|
| `email LIKE '%99@mail.com'` | **12 ms** |
| `right(email, 11) = '99@mail.com'` | 20 ms |
| `email ILIKE '%99@MAIL.com'` | 73 ms |
| `email ~ '99@mail\.com$'` | **109 ms** |

A regular expression costs about nine times as much as a simple `LIKE`. For some thousand rows, that doesn't matter. For large tables, use the simplest tool that does the job.

### 10.1 Searching by a cleaned value

A customer calls, and support searches for the number, however it was stored. The last ten digits identify it:

```sql
EXPLAIN (ANALYZE, BUFFERS OFF)
SELECT * FROM lab_contacts
WHERE  right(regexp_replace(phone, '\D', '', 'g'), 10) = '1300000700';
```

```
 Gather  (cost=1000.00..4886.82 rows=1000 width=36) (actual time=0.122..49.752 rows=1.00 loops=1)
   Workers Planned: 1
   Workers Launched: 1
   ->  Parallel Seq Scan on lab_contacts  (cost=0.00..3786.82 rows=588 width=36) (actual time=23.511..47.745 rows=0.50 loops=2)
         Filter: ("right"(regexp_replace(phone, '\D'::text, ''::text, 'g'::text), 10) = '1300000700'::text)
         Rows Removed by Filter: 100000
 Execution Time: 49.761 ms
```

Every phone number is cleaned again, for every search. An index on the **same expression** stores the results (Lesson 9.2):

```sql
CREATE INDEX lab_contacts_phone_idx ON lab_contacts (right(regexp_replace(phone, '\D', '', 'g'), 10));
ANALYZE lab_contacts;

EXPLAIN (ANALYZE, BUFFERS OFF)
SELECT * FROM lab_contacts
WHERE  right(regexp_replace(phone, '\D', '', 'g'), 10) = '1300000700';
```

```
 Index Scan using lab_contacts_phone_idx on lab_contacts  (cost=0.42..8.44 rows=1 width=36) (actual time=0.005..0.006 rows=1.00 loops=1)
   Index Cond: ("right"(regexp_replace(phone, '\D'::text, ''::text, 'g'::text), 10) = '1300000700'::text)
   Index Searches: 1
 Execution Time: 0.010 ms
```

It's a repair for data that you can't change. The better solution is the one ShopNest has: **clean the value once, when it comes in**, and let a constraint protect the format. Then a normal index and `=` are enough, and nobody has to remember the expression.

```sql
DROP TABLE lab_contacts;
```

---

## 11. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Trusting `btrim` or `\s` with data from Excel | Values look equal and aren't | Replace `U+00A0` first |
| `first_name \|\| ' ' \|\| last_name` with a `NULL` | The whole name is `NULL` | `concat_ws(' ', …)` |
| `regexp_replace` without `'g'` | Only the first match is replaced | `'g'` |
| `\b` for a word boundary | Never matches, no error | `\y`, or `\m` and `\M` |
| No `^` and `$` when checking a value | `abc 01711000001 xyz` is accepted | Both anchors |
| `regexp_matches` in the `SELECT` list | Rows without a match disappear | `regexp_match`, or `LEFT JOIN LATERAL` |
| `.*?` at the beginning, then `\d+` | Only one digit is found | `[^…]*` or `\D*` |
| Removing `\D` from any text | Bangla digits vanish, two numbers become one | `translate` first, then check the length |
| `lpad` for a number that can grow | It's cut without an error | Enough places |
| A cast without a check | One bad value stops the import | `CASE WHEN … THEN v::numeric END` |
| Guessing what a bad value means | Wrong data that looks right | `NULL`, and a list for a person |

---

## 12. Exercises

**Q1.** Show each product's SKU split into its three parts, for the category "lighting", using `split_part`.

**Q2.** Write a query that finds all products whose description contains a **measurement**, such as `350ml`, `26cm` or `1.5L`, and extracts it.

**Q3.** Logs shouldn't contain complete personal data. Show all customers' emails as `n***@mail.com`, and phone numbers with only the last three digits visible.

**Q4.** Turn product names into slugs for URLs: small letters, hyphens instead of everything that isn't a letter or digit, and none at the beginning or end. Test it with `'  Wool & Throw  Blanket! '`, too.

**Q5.** Why does `SELECT '01711000001' ~ '\b01'` return false? Write it correctly.

**Q6.** Sort the values `'A10', 'A9', 'A2'` so that the numbers are in their natural order.

**Q7.** Message 5 contains a phone number. Extract phone numbers from all messages, in the format `+8801XXXXXXXXX`, and keep the messages without one in the result.

**Q8.** A colleague wants a constraint `CHECK (full_name ~ '^[A-Z][a-z]+ [A-Z][a-z]+$')`. Which real people couldn't register? What would you suggest?

**Q9.** Clean up the practice tables.

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.**

```sql
SELECT p.sku, split_part(p.sku, '-', 1) AS part_1,
       split_part(p.sku, '-', 2) AS part_2, split_part(p.sku, '-', 3) AS part_3
FROM   products p
JOIN   categories c ON c.id = p.category_id
WHERE  c.slug = 'lighting'
ORDER  BY p.id;
```

```
     sku     | part_1 | part_2 | part_3
-------------+--------+--------+--------
 LGT-LMP-TBL | LGT    | LMP    | TBL
 LGT-PND-RTN | LGT    | PND    | RTN
 LGT-LMP-DSK | LGT    | LMP    | DSK
 LGT-STR-LED | LGT    | STR    | LED
```

**A2.**

```sql
SELECT sku, description,
       substring(description FROM '\m\d+(?:\.\d+)?(?:x\d+)?(?:ml|cm|m|L)\M') AS measurement
FROM   products
WHERE  description ~ '\m\d+(\.\d+)?(x\d+)?(ml|cm|m|L)\M'
ORDER  BY id;
```

```
     sku      |        description        | measurement
--------------+---------------------------+-------------
 KIT-MUG-350  | Handmade stoneware, 350ml | 350ml
 KIT-KETL-STL | Stovetop, 1.5L            | 1.5L
 KIT-PAN-CI   | Pre-seasoned, 26cm        | 26cm
 DEC-RUG-JUT  | 120x180cm                 | 120x180cm
 LGT-STR-LED  | 10m, warm white           | 10m
 TEX-CUS-CTN  | 45x45cm                   | 45x45cm
```

The `(?:…)` groups matter in `substring`: with a normal group, it would return only that group's content. `(?:x\d+)?` is for `120x180cm`.

**A3.**

```sql
SELECT regexp_replace(email, '^(.)[^@]*', '\1***')      AS email,
       regexp_replace(phone, '\d(?=\d{3})', '*', 'g')   AS phone
FROM   customers
ORDER  BY id
LIMIT  4;
```

```
     email     |     phone
---------------+----------------
 r***@mail.com | +**********001
 k***@mail.com |
 n***@mail.com | +**********003
 f***@mail.com | +**********004
```

`(?=\d{3})` is a **lookahead**: a digit that is followed by three more. Those three aren't part of the match, so they stay.

**A4.**

```sql
SELECT name,
       btrim(regexp_replace(lower(name), '[^a-z0-9]+', '-', 'g'), '-') AS slug
FROM   (SELECT name FROM products WHERE id IN (2, 15)
        UNION ALL VALUES ('  Wool & Throw  Blanket! ')) AS t
ORDER  BY name;
```

```
           name            |        slug
---------------------------+---------------------
 Bamboo Serving Tray       | bamboo-serving-tray
 LED String Lights         | led-string-lights
   Wool & Throw  Blanket!  | wool-throw-blanket
```

`+` makes one hyphen of several characters, and `btrim(…, '-')` removes those at the ends. Letters like `é` would become hyphens as well. Lesson 16.2 has `unaccent` for that.

**A5.** In PostgreSQL, `\b` is the backspace character. `'\y01'` or `'\m01'` is correct:

```sql
SELECT '01711000001' ~ '\b01' AS b, '01711000001' ~ '\y01' AS y;
```

```
 b | y
---+---
 f | t
```

**A6.** Sort by the text part, then by the number **as a number**:

```sql
SELECT v FROM (VALUES ('A10'), ('A9'), ('A2')) AS t(v)
ORDER  BY substring(v FROM '^\D*'), substring(v FROM '\d+$')::int;
```

```
  v
-----
 A2
 A9
 A10
```

**A7.**

```sql
SELECT m.id,
       '+880' || right(regexp_replace(t.match[1], '\D', '', 'g'), 10) AS phone
FROM   support_messages m
LEFT   JOIN LATERAL regexp_matches(m.body, '((?:\+?880|\m0)1[3-9](?:[ -]?\d){8})\M', 'g') AS t(match) ON true
ORDER  BY m.id;
```

```
 id |     phone
----+----------------
  1 |
  2 |
  3 |
  4 |
  5 | +8801711000001
  6 |
```

`(?:[ -]?\d){8}` means eight digits, each with an optional space or hyphen before it.

**A8.** Among ShopNest's contacts alone: "Mou" (one name) and "Robert O'Neil" (an apostrophe). Also anyone with three names, "Md. Abdul Karim", "Fatema-Tuz-Zohra", "José", and everyone who writes their name in Bangla. Names don't follow a pattern. Check only that it isn't empty, as ShopNest does: `btrim(full_name) <> ''`.

**A9.**

```sql
DROP TABLE import_contacts, support_messages, clean_contacts;
```

</details>

---

## Summary

- **Look first.** `length()` and `ascii()` show what you can't see. The non-breaking space from Excel survives `btrim` and `\s`.
- Use simple functions where they're enough: `split_part`, `left`, `replace`, `translate`, `concat_ws`. **`||` with `NULL` is `NULL`**, and **`lpad` cuts**.
- **`~`** matches a regular expression. With `^` and `$` you check a value, without them you search in it.
- PostgreSQL isn't JavaScript: **`\y` instead of `\b`**, and the first quantifier decides whether the whole pattern is greedy.
- `regexp_replace` needs **`'g'`** for all matches. `regexp_match` returns one result, **`regexp_matches`** one row for each match, and none for rows without one.
- Clean in steps, accept only what you **recognize**, and give the rest to a person with a reason.
- A pattern knows what something looks like. Whether it **exists** is answered by a join.
- Check text before a cast, inside a **`CASE`**. Clean data when it comes in, and protect it with a constraint.

🎉 **You've finished Section 5 (Advanced Querying).**

**Next:** [Lesson 6.1: JSONB](../6_postgres_power_types/1_jsonb.md). A mug has a volume, a lamp has a voltage and a rug has a size. How to store attributes that differ from product to product, and how to search them.

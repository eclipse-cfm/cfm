# The CFM Query Language

## Overview

The CFM query language is a predicate-based system designed to work with both in-memory storage and Postgres
databases. It uses [ANTLR](https://www.antlr.org/) for parsing human-readable query syntax into
structured predicate objects that can be evaluated against any data source.

## Architecture

### Core Components

1. **Query String Syntax** - Human-readable query expressions (parsed via ANTLR grammar)
2. **Predicates** - Abstract representation of query conditions
3. **Field Matcher** - Strategy pattern for field value extraction and comparison
4. **Storage Adapters** - Implementations for in-memory and database backends

## Query Syntax

The query language supports both simple and complex query expressions.

### Basic Syntax Structure

`field operator value`

### Field Names

A field is named as in the JSON that the API returns, for example `definitionId` or `orchestrationType`. The case of the
name does not matter. The names of the Go fields, such as `DefinitionID`, work as well.

A dot leads to a nested field, for example `properties.group`. In a JSONB column of Postgres, the case of the names
after the first dot does matter, so use the JSON name as it is written.

### Comparison Operators

| Operator | Meaning               | Example              |
|----------|-----------------------|----------------------|
| =        | Equal                 | status = 'active'    |
| !=       | Not equal             | status != 'inactive' |
| \>       | Greater than          | count > 10           |
| \>=      | Greater than or equal | count >= 10          |
| <        | Less than             | count < 100          |
| <=       | Less than or equal    | count <= 100         |

### String Operations

| Operator    | Meaning                        | Example                       |
|-------------|--------------------------------|-------------------------------|
| LIKE        | Pattern matching               | name LIKE 'John%'             |
| NOT LIKE    | Negated pattern matching       | name NOT LIKE 'John%'         |
| CONTAINS    | Substring matching             | description CONTAINS 'urgent' |
| STARTS_WITH | Prefix matching                | code STARTS_WITH 'ERR'        |
| ENDS_WITH   | Suffix matching                | filename ENDS_WITH '.log'     |

All string operators are case-sensitive, and behave the same in the in-memory store and in Postgres:

- A `LIKE` pattern has to match the whole value. `%` stands for any number of characters and `_` for exactly one. A
  backslash makes the next character an ordinary one, for example `discount LIKE '50\%'`.
- `CONTAINS`, `STARTS_WITH` and `ENDS_WITH` take plain text, in which `%` and `_` have no special meaning.
- A field without a value never matches, not even for `NOT LIKE`.
- For an array, it is enough that one element matches.
- A value that is not text, such as a number, is compared by its text.

## Collection Operations

| Operator | Meaning          | Example                               |
|----------|------------------|---------------------------------------|
| IN       | Value in set     | status IN ('active', 'pending')       |
| NOT IN   | Value not in set | status NOT IN ('deleted', 'archived') |

## NULL Checks

| Operator    | Meaning           | Example                 |
|-------------|-------------------|-------------------------|
| IS NULL     | Field is null     | description IS NULL     |
| IS NOT NULL | Field is not null | description IS NOT NULL |

### Compound Predicates

Combine multiple conditions using logical operators:

**AND Operator** - All conditions must be true:

`field1 = 'value1' AND field2 > 100 AND field3 STARTS_WITH 'prefix'`

**OR Operator** - At least one condition must be true:

`status = 'active' OR status = 'pending' OR status = 'processing'`

**Nested Expressions** with parentheses:

`(status = 'active' OR status = 'pending') AND priority > 5`

**Precedence** - `AND` binds tighter than `OR`, as in SQL. These two are the same:

`status = 'active' OR status = 'pending' AND priority > 5`

`status = 'active' OR (status = 'pending' AND priority > 5)`

### Limits

A query string is checked before it is parsed, because the query endpoints take it from the caller:

| Limit                                 | Value           | Constant                   |
|---------------------------------------|-----------------|----------------------------|
| Length of the predicate               | 4096 characters | `query.MaxPredicateLength` |
| Nesting depth of parentheses          | 32 levels       | `query.MaxPredicateDepth`  |
| Size of the request body (all bodies) | 1 MiB           | `handler.MaxPayloadSize`   |

A predicate over a limit is rejected with `400 Bad Request`, and a request body over the limit with
`413 Request Entity Too Large`. The parentheses of an `IN` list count as one level, and parentheses inside a string
value do not count. The limits exist because the cost of parsing grows quickly with the nesting depth: without them a
single small request could keep a CPU core busy for minutes.

Parsing stops at the first error, so the error message names one problem at a time. A character outside the grammar and
an unclosed string value are errors, they are not skipped.

### Paging

The body of a query request can carry `offset`, `limit` and `count` next to the predicate:

| Field    | Range         | Meaning                                                                  |
|----------|---------------|--------------------------------------------------------------------------|
| `offset` | 0 or more     | The number of matching entities to skip. A missing value means 0         |
| `limit`  | 0 to 10000    | The largest number of entities to return. 0 or a missing value means 100 |
| `count`  | true or false | Whether to count all matching entities. A missing value means false      |

A value outside its range is rejected with `400 Bad Request`, it is not corrected. This includes a `limit` above
10000 (`model.MaxQueryLimit`), so one request never returns more than that number of entities. A request without a
limit returns at most 100 entities (`model.DefaultQueryLimit`).

Counting takes a second pass over the matching entities, so the server only counts when the request sets `count` to
`true`. The `X-Total-Count` header of the response then carries the number of all matching entities, and the `Link`
header the offsets of the neighbouring pages, including the next and the last one. Without `count`, there is no
`X-Total-Count` header, and the `Link` header names only the page itself, the previous and the first page: a caller
that reads all pages requests the next offset as long as a page is full. To read another page, the caller sends the
request again with that offset in the body.

Pages are read with an offset, so the database still reads the entities before the offset. A query for a page far from
the start takes longer than one for the first page.

The query endpoints parse the predicate before they start the database transaction, so a rejected request does not
take a connection from the pool.

The entities are streamed while they are read from the database. The response is flushed with the first entity and
then every 100 entities. An error before the first entity is sent is answered with an error status. After that the
status `200 OK` is already sent, so the server aborts the connection and does not close the JSON array. A caller must treat a failed transfer as a failed query, and not use the entities it received.

### Example Queries

Simple equality:

`correlationId = '12345'`

Nested object field access:

`properties.group = 'suppliers'`

Complex filtering:

`(state = 'RUNNING' AND priority >= 1) OR (state = 'PENDING' AND createdTimestamp > '2025-01-01')`

String operations:

`orchestrationType STARTS_WITH 'provisioning' AND state != 'FAILED'`

## Predicate System

### Predicate Interface

All predicates implement the Predicate interface with two methods:

``` go
type Predicate interface {
    // Matches evaluates the predicate against an object
    Matches(obj any, matcher FieldMatcher) bool
    
    // String returns a human-readable representation
    String() string
}
```

### Atomic Predicates

Single condition predicates consisting of:

- **Field** - The object property to test
- **Operator** - The comparison operation
- **Value** - The comparison value

``` go
predicate := &AtomicPredicate{
    Field:    "state",
    Operator: "=",
    Value:    "RUNNING",
}
```

### Compound Predicates

Logical combinations of multiple predicates:

``` go
query.And(
    query.Or(
        query.Eq("state", "RUNNING"),
        query.Eq("state", "PENDING"),
    ),
    query.Gte("priority", 1),
)
```

## Field Matcher Strategy

The `FieldMatcher` interface enables custom logic for different data types.

### Default Field Matcher

The `DefaultFieldMatcher` provides reflection-based matching: Navigates nested object structures using dot notation (
e.g.,
properties.group) Supports standard Go types (strings, numbers, times, booleans) Type-safe comparisons

### Custom Field Matchers

Different storage backends can implement custom matchers for optimization: In-Memory: Direct object navigation
Postgres: Field extraction from JSON/JSONB columns Other DBs: Adapter-specific implementations.

## In-Memory Storage Implementation

### Query Processing Flow

``` 
1. Query String (e.g., "status = 'active' AND count > 10")
↓
2. ANTLR Parser → Predicate Object
↓
3. InMemoryEntityStore.FindByPredicate()
↓
4. Iterate entities and evaluate Predicate.Matches()
↓
5. Return matching entities
```

## Postgres Storage Implementation

### Query Translation

```
Predicate Object → SQL WHERE Clause → Postgres Query
```

### Operator Mapping

| Predicate Operator | SQL Translation                                     |
|--------------------|-----------------------------------------------------|
| =                  | column = value                                      |
| !=                 | column != value                                     |
| \>                 | column > value                                      |
| IN                 | column IN (...)                                     |
| LIKE               | column LIKE pattern                                 |
| NOT LIKE           | column NOT LIKE pattern                             |
| CONTAINS           | column LIKE '%value%', wildcards in value escaped   |
| STARTS_WITH        | column LIKE 'value%', wildcards in value escaped    |
| ENDS_WITH          | column LIKE '%value', wildcards in value escaped    |
| IS NULL            | column IS NULL                                      |

### Example Translation

Predicate:

``` go
query.And(
    query.Eq("state", "active"),
    query.Gt("priority", 5),
)
```

SQL WHERE Clause:

`WHERE state = 'active' AND priority > 5`

## CFM Entities

The query language can be used to query CFM entities:

- **Orchestrations**: Filter by state, type, correlation ID, timestamps, for example with
  `POST /api/v1alpha1/orchestrations/query` and the body `{"predicate": "state = 3", "offset": 0, "limit": 50}`
- **Definitions**: Search orchestration and activity definitions
- **Entities of a manager**: A manager that builds on the engine can use the query language for its own entities. The
  Tenant Manager of [cfm-dataspace](https://github.com/eclipse-cfm/cfm-dataspace) uses it for tenants, participant
  profiles and VPA metadata, which the examples with `vpas` below are taken from

### JSONB Support

JSONB query types enable querying of JSON-structured data stored in Postgres JSONB columns. The system supports two
primary JSONB field type categories with different query semantics. 

### JSONB Field Types 

The `JSONBFieldType` enum defines how JSONB fields should be handled during query construction:

#### JSONBFieldTypeScalar

- **Purpose**: Direct accessor for scalar JSONB values or nested objects
- **Use Case**: Simple properties, nested configuration objects, metadata fields
- **SQL Translation**: Uses direct path accessors (`->>` for text, `->` for JSON)
- **Example**: `metadata.environment`, `config.database.host`
- **Query Pattern**: Direct comparison without array traversal

``` go
builder.WithJSONBFieldTypes(map[string]sqlstore.JSONBFieldType{
   "metadata": sqlstore.JSONBFieldTypeScalar,
})
```

#### JSONBFieldTypeArrayOfObjects

- **Purpose**: Query arrays containing object elements
- **Use Case**: Arrays of complex entities like VPAs, activities, profiles
- **SQL Translation**: Uses `jsonb_array_elements()` for element iteration
- **Example**: `vpas.type`, `vpas.cell.id`, `activities.name`
- **Query Pattern**: Searches across array elements using EXISTS conditions

``` go
builder.WithJSONBFieldTypes(map[string]sqlstore.JSONBFieldType{
   "vpas": sqlstore.JSONBFieldTypeArrayOfObjects,
   "activities": sqlstore.JSONBFieldTypeArrayOfObjects,
})

```

#### JSONBFieldTypeArrayOfScalars

- **Purpose**: Query arrays containing scalar values (strings, numbers)
- **Use Case**: Tag lists, state arrays, simple value collections
- **SQL Translation**: Uses `jsonb_array_elements()` with scalar comparisons
- **Example**: Array of strings or numbers

``` go
builder.WithJSONBFieldTypes(map[string]sqlstore.JSONBFieldType{
   "tags": sqlstore.JSONBFieldTypeArrayOfScalars,
})

```

#### JSONBFieldTypeMapOfArrays

- **Purpose**: Query nested maps containing array values
- **Use Case**: Dynamic configurations, indexed collections, multi-valued properties
- **SQL Translation**: Uses `jsonb_each()` for map iteration combined with array element access
- **Example**: `config.environments`, `settings.regions`, `features.flags`
- **Query Pattern**: Searches across map entries and their array elements using EXISTS conditions


### Configuration

#### Setting Up JSONB Fields

Create a and configure field types: `PostgresJSONBBuilder

``` go 
builder := sqlstore.NewPostgresJSONBBuilder().WithJSONBFieldTypes(map[string]sqlstore.JSONBFieldType{
   "metadata":    sqlstore.JSONBFieldTypeScalar,
   "vpas":        sqlstore.JSONBFieldTypeArrayOfObjects,
   "activities":  sqlstore.JSONBFieldTypeArrayOfObjects,
   "tags":        sqlstore.JSONBFieldTypeArrayOfScalars,
})
```

Or using `WithJSONBFields()` with default (ArrayOfObjects):

``` go
builder := sqlstore.NewPostgresJSONBBuilder().WithJSONBFields("vpas", "activities")
```

### Supported Query Operators

#### Comparison Operators

| Operator            | JSONB SQL Pattern                 | Field Type Support | Use Case                    |
|---------------------|-----------------------------------|--------------------|-----------------------------|
| `=` (Equal)         | Direct comparison or array EXISTS | All types          | Exact value match           |
| `!=` (NotEqual)     | Direct comparison or array EXISTS | All types          | Exclude specific values     |
| `>` (Greater)       | Numeric cast comparison           | Scalar, Array      | Numeric thresholds          |
| `<` (Less)          | Numeric cast comparison           | Scalar, Array      | Numeric thresholds          |
| `>=` (GreaterEqual) | Numeric cast comparison           | Scalar, Array      | Numeric ranges              |
| `<=` (LessEqual)    | Numeric cast comparison           | Scalar, Array      | Numeric ranges              |
| `IN`                | Array of values                   | All types          | Multiple value matching     |
| `NOT IN`            | Array of values                   | All types          | Exclude multiple values     |
| `IS NULL`           | NULL check                        | All types          | Missing field detection     |
| `IS NOT NULL`       | NOT NULL check                    | All types          | Field presence check        |
| String operators    | `LIKE` on the text of the value   | All types          | Matching a part of a value  |
| `@>` (Contains)     | JSONB contains operator           | Scalar, Array      | Document/object containment |

`CONTAINS` becomes `@>` only when it is used on a whole JSONB column of objects, without a path. The value then has to be
a JSON document, and the in-memory store does not support this form. With a path, for example
`metadata.environment CONTAINS 'prod'`, and on an array of scalar values, it matches a part of the text.

### Query Examples

#### Scalar JSONB Field Queries

Query nested object properties:

``` go
// metadata.environment = 'prod'
predicate := query.Eq("metadata.environment", "prod")

// metadata.config.database.host = 'localhost'
predicate := query.Eq("metadata.config.database.host", "localhost")

// metadata.score > 75
predicate := query.Gt("metadata.score", 75)
```

#### Array of Objects Queries

Query properties of array elements:

``` go
// VPA array: vpas.type = 'connector'
predicate := query.Eq("vpas.type", "connector")

// Nested object in array: vpas.cell.id = 'cell-prod'
predicate := query.Eq("vpas.cell.id", "cell-prod")

// Multiple conditions on array: vpas.type = 'connector' AND vpas.state = 'active'
predicate := query.And(
    query.Eq("vpas.type", "connector"),
    query.Eq("vpas.state", "active"),
)
```

#### Numeric Comparisons

``` go
// metadata.priority > 5
predicate := query.Gt("metadata.priority", 5)

// metadata.priority <= 10
predicate := query.Lte("metadata.priority", 10)

// metadata.score IN (70, 80, 90)
predicate := query.In("metadata.score", 70, 80, 90)
```

#### NULL Checks

``` go
// metadata.status IS NULL
predicate := query.IsNull("metadata.status")

// vpas.cell IS NOT NULL
predicate := query.IsNotNull("vpas.cell")
```

#### Complex Compound Queries

``` go
// (type = "connector" AND state = "active") OR (type = "credential-service")
predicate := query.Or(
    query.And(
        query.Eq("vpas.type", "connector"),
        query.Eq("vpas.state", "active"),
    ),
    query.Eq("vpas.type", "credential-service"),
)

// metadata.environment = "prod" AND metadata.region = "us-east"
predicate := query.And(
    query.Eq("metadata.environment", "prod"),
    query.Eq("metadata.region", "us-east"),
)

// metadata.status IN ("active", "pending")
predicate := query.In("metadata.status", "active", "pending")
```

#### Real-World Usage Examples

##### Tenant Manager (`tmanager/sqlstore` in [cfm-dataspace](https://github.com/eclipse-cfm/cfm-dataspace))

Querying participant profiles with VPAs:

- Filter by VPA type: `vpas.type = 'connector'`
- Filter by VPA cell: `vpas.cell.id = 'prod-cell-1'`
- Complex: `vpas.type = 'connector' AND vpas.state != 'disposed'`

Querying tenant properties:

- Metadata matching: `properties.region = 'us-east'`
- Nested config: `properties.config.environment = 'prod'`

##### Provision Manager (`pmanager/sqlstore`)

Querying orchestration definitions:

- Array of objects: `activities.type = 'ProcessTask'`
- Nested array search: `schema.properties.name = 'processId'`
- Multiple activities: `activities.type IN ('ProcessTask', 'ServiceTask')`
